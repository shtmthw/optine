// Package harnessProxy is the HTTP proxy every network request from bash goes
// through. It decides per host and port: the workspace denylist refuses, the
// allowlist and earlier answers allow, and anything else is asked of the user
// while a bash command runs. Hosts are resolved only after a request is
// allowed, and every decision goes to the audit log.
//
// In Secure Mode the proxy is the only way out. On Linux the sandbox has no
// network at all, and a relay inside it forwards 127.0.0.1:RelayPort to this
// proxy's unix socket. On macOS and Windows the system lets a sandboxed
// command connect to one loopback listener of this proxy and nothing else. In
// Casual Mode bash is only pointed at the proxy through the proxy environment
// variables, which tools are free to ignore.
package harnessProxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/optine/internal/harnessPermissions"
)

// Answer is the user's reply to a network prompt.
type Answer int

const (
	Deny    Answer = iota // zero value: anything unclear is a no
	Once                  // this request only
	Session               // this host and port for the rest of the process
	Always                // saved in the workspace allowlist (Secure Mode prompts only)
)

// AskFunc asks the user whether bash may connect to hostport. secure says
// which mode the request came from, which decides the prompt's buttons.
type AskFunc func(hostport string, secure bool) Answer

const dialTimeout = 30 * time.Second

var (
	mu           sync.Mutex
	workspace    string              // whose allowlist applies
	sessionAllow = map[string]bool{} // host:port answered Session
	sessionDeny  = map[string]bool{} // host:port answered No
	allowAll     bool                // Casual Mode only, set by /network
	asker        AskFunc             // set while a bash command runs
	inflight     sync.WaitGroup      // prompts still waiting for an answer

	askMu sync.Mutex // one network prompt at a time

	casualOnce sync.Once
	casualURL  string
	casualErr  error

	secureOnce   sync.Once
	secureSocket string
	secureErr    error

	secureURLOnce sync.Once
	secureURL     string
	secureURLErr  error
)

// SetWorkspace selects the workspace whose allow and deny lists apply.
func SetWorkspace(root string) {
	mu.Lock()
	defer mu.Unlock()
	workspace = root
}

// SetAllowAll makes Casual Mode allow every domain without asking. Secure
// Mode ignores it.
func SetAllowAll(on bool) {
	mu.Lock()
	defer mu.Unlock()
	allowAll = on
}

// AllowAll reports whether Casual Mode allows every domain.
func AllowAll() bool {
	mu.Lock()
	defer mu.Unlock()
	return allowAll
}

// Attend installs ask for the duration of one bash command. Requests that
// arrive while no command runs are denied, since nobody is there to ask. The
// returned release waits for prompts still open before it returns, so a
// late prompt can never read the answer meant for the next one.
func Attend(ask AskFunc) (release func()) {
	mu.Lock()
	asker = ask
	mu.Unlock()

	return func() {
		mu.Lock()
		asker = nil
		mu.Unlock()
		inflight.Wait()
	}
}

// Env returns the proxy variables that point bash's tools at proxyURL.
// NO_PROXY is never set. The lowercase names come last: Windows keeps only the
// last of two names that differ in case, and curl and wget need that one.
func Env(proxyURL string) []string {
	var env []string
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env = append(env, k+"="+proxyURL)
	}

	return env
}

// CasualURL starts, once, the loopback listener Casual Mode bash is pointed
// at, and returns its URL.
func CasualURL() (string, error) {
	casualOnce.Do(func() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			casualErr = fmt.Errorf("starting the network proxy: %w", err)
			return
		}
		go serve(ln, false, "")
		casualURL = "http://" + ln.Addr().String()
	})

	return casualURL, casualErr
}

// SecureSocket starts, once, the unix socket the sandbox relay forwards to,
// and returns its path. It lives in a fresh 0700 temp dir: a socket path is
// limited to about 100 bytes, which a deep config dir can exceed. The dir is
// named after this process, and dirs of processes that are gone are removed.
func SecureSocket() (string, error) {
	secureOnce.Do(func() {
		removeStaleSocketDirs()
		dir, err := os.MkdirTemp("", fmt.Sprintf("optine-proxy-%d-", os.Getpid()))
		if err != nil {
			secureErr = fmt.Errorf("starting the network proxy: %w", err)
			return
		}
		path := filepath.Join(dir, "proxy.sock")
		ln, err := net.Listen("unix", path)
		if err != nil {
			secureErr = fmt.Errorf("starting the network proxy: %w", err)
			return
		}
		go serve(ln, true, "")
		secureSocket = path
	})

	return secureSocket, secureErr
}

// SecureURL starts, once, the loopback listener for sandboxes that have no
// network of their own (macOS, Windows), and returns its URL. The sandbox lets
// a command connect to nothing else. Other programs on this machine can
// connect too, and would get what the user allowed bash, so the URL holds a
// password.
func SecureURL() (string, error) {
	secureURLOnce.Do(func() {
		ln, err := listenSecure()
		if err != nil {
			secureURLErr = fmt.Errorf("starting the network proxy: %w", err)
			return
		}
		login := "optine:" + rand.Text()
		go serve(ln, true, login)
		secureURL = "http://" + login + "@" + ln.Addr().String()
	})

	return secureURL, secureURLErr
}

// SecurePorts are the ports SecureURL listens on where the sandbox's firewall
// rules have to name them beforehand (Windows): the first free one of these.
// They are below the range the system hands out by itself.
var SecurePorts = [2]uint16{41840, 41871}

func listenSecure() (ln net.Listener, err error) {
	if runtime.GOOS != "windows" {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	for port := SecurePorts[0]; port <= SecurePorts[1]; port++ {
		if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		}
	}

	return nil, err
}

// serve answers on ln. login, when set, is the user:password every request
// has to carry.
func serve(ln net.Listener, secure bool, login string) {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(login))
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := r.Header.Get("Proxy-Authorization")
			if login != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				w.Header().Set("Proxy-Authenticate", `Basic realm="optine"`)
				http.Error(w, "optine proxy: use the proxy URL in the environment, with its password", http.StatusProxyAuthRequired)
				return
			}
			handle(w, r, secure)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	_ = srv.Serve(ln)
}

func handle(w http.ResponseWriter, r *http.Request, secure bool) {
	if r.Method == http.MethodConnect {
		serveConnect(w, r, secure)
		return
	}
	serveHTTP(w, r, secure)
}

// serveConnect tunnels an HTTPS (or any TCP) connection once it is allowed.
func serveConnect(w http.ResponseWriter, r *http.Request, secure bool) {
	hostport := withPort(r.Host, "443")
	if !allowed(r.Method, hostport, secure) {
		http.Error(w, "optine proxy: connection to "+hostport+" was not allowed", http.StatusForbidden)
		return
	}

	dst, err := dial(r.Context(), hostport)
	if err != nil {
		http.Error(w, "optine proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer dst.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "optine proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	src, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer src.Close()

	if _, err := io.WriteString(src, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}

	pipe(src, dst, buf.Reader)
}

// serveHTTP forwards a plain-HTTP request sent in absolute form.
func serveHTTP(w http.ResponseWriter, r *http.Request, secure bool) {
	if !r.URL.IsAbs() || r.URL.Scheme != "http" {
		http.Error(w, "optine proxy: send absolute http:// URLs, or CONNECT for https", http.StatusBadRequest)
		return
	}

	hostport := withPort(r.URL.Host, "80")
	if !allowed(r.Method, hostport, secure) {
		http.Error(w, "optine proxy: request to "+hostport+" was not allowed", http.StatusForbidden)
		return
	}

	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		out.Header.Del(h)
	}

	resp, err := transport.RoundTrip(out)
	if err != nil {
		http.Error(w, "optine proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// transport never follows redirects (the client asks again, and that request
// is decided on its own) and dials only through dial.
var transport = &http.Transport{
	Proxy:           nil,
	DialContext:     func(ctx context.Context, _, addr string) (net.Conn, error) { return dial(ctx, addr) },
	MaxIdleConns:    16,
	IdleConnTimeout: 30 * time.Second,
}

// allowed decides one request and writes the decision to the audit log. A
// decision that cannot be logged is a denial.
func allowed(method, hostport string, secure bool) bool {
	ok, by, reason := decide(hostport, secure)

	decision := "deny"
	if ok {
		decision = "allow"
	}

	mode := "casual"
	if secure {
		mode = "secure"
	}

	mu.Lock()
	ws := workspace
	mu.Unlock()

	auditPath, err := harnessPermissions.DefaultAuditPath()
	if err != nil {
		return false
	}
	if err := harnessPermissions.WriteAudit(auditPath, harnessPermissions.AuditRecord{
		Command:  "network " + method + " " + hostport,
		Dir:      ws,
		Decision: decision,
		By:       by,
		Reason:   mode + " mode: " + reason,
	}); err != nil {
		return false
	}

	return ok
}

// decide returns whether bash may reach hostport, who decided and why.
func decide(hostport string, secure bool) (ok bool, by, reason string) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || host == "" || port == "" {
		return false, "policy", "not a host:port target"
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	key := net.JoinHostPort(host, port)

	mu.Lock()
	ws := workspace
	mu.Unlock()

	if ok, decided, by, reason := fixedDecision(ws, key, host, port, secure); decided {
		return ok, by, reason
	}

	mu.Lock()
	ask := asker
	if ask != nil {
		inflight.Add(1)
	}
	mu.Unlock()
	if ask == nil {
		return false, "policy", "unknown host and no bash command is running to ask about it"
	}
	defer inflight.Done()

	askMu.Lock()
	defer askMu.Unlock()

	// Another request to the same host may have been answered while this one
	// waited for the prompt.
	if ok, decided, by, reason := fixedDecision(ws, key, host, port, secure); decided {
		return ok, by, reason
	}

	switch ask(key, secure) {
	case Once:
		return true, "user", "allowed once"

	case Session:
		mu.Lock()
		sessionAllow[key] = true
		mu.Unlock()
		return true, "user", "allowed for this session"

	case Always:
		mu.Lock()
		sessionAllow[key] = true
		mu.Unlock()
		if err := saveAllow(ws, key); err != nil {
			return true, "user", "allowed always, but saving the allowlist failed: " + err.Error()
		}
		return true, "user", "allowed always for this workspace"

	default:
		mu.Lock()
		sessionDeny[key] = true
		mu.Unlock()
		return false, "user", "denied by the user for this session"
	}
}

// fixedDecision applies everything except the prompt. The denylist beats
// every allow.
func fixedDecision(ws, key, host, port string, secure bool) (ok, decided bool, by, reason string) {
	list, err := loadList(ws)
	if err != nil {
		return false, true, "policy", "the workspace allowlist cannot be read: " + err.Error()
	}

	mu.Lock()
	defer mu.Unlock()

	switch {
	case matches(list.Deny, host, port):
		return false, true, "denylist", "on the workspace denylist"
	case sessionDeny[key]:
		return false, true, "user", "denied earlier this session"
	case matches(list.Allow, host, port):
		return true, true, "allowlist", "on the workspace allowlist"
	case sessionAllow[key]:
		return true, true, "user", "allowed earlier this session"
	case allowAll && !secure:
		return true, true, "allow-all", "Casual Mode allows every domain this session (/network)"
	}

	return false, false, "", ""
}

// dial resolves host only now that it is allowed. A name that resolves to
// loopback, link-local or an unspecified address is refused, so an approved
// domain cannot be pointed at services on this machine (DNS rebinding);
// approving the address itself (127.0.0.1:5432, localhost:8080) still works.
func dial(ctx context.Context, hostport string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}

	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if err := refuseLocal(host, ips); err != nil {
		return nil, err
	}

	d := net.Dialer{Timeout: dialTimeout}
	lastErr := fmt.Errorf("%s has no addresses", host)
	for _, ip := range ips {
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return c, nil
		}
		lastErr = err
	}

	return nil, lastErr
}

// refuseLocal refuses a domain name that resolved to this machine. An IP
// address or "localhost" asked for by name was approved as such.
func refuseLocal(host string, ips []net.IPAddr) error {
	if net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") {
		return nil
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsLinkLocalMulticast() || ip.IP.IsUnspecified() {
			return fmt.Errorf("%s resolves to the local address %s, refused", host, ip.IP)
		}
	}

	return nil
}

// withPort adds def when hostport has no port.
func withPort(hostport, def string) string {
	if _, _, err := net.SplitHostPort(hostport); err == nil {
		return hostport
	}

	return net.JoinHostPort(strings.Trim(hostport, "[]"), def)
}

// pipe copies both ways until both directions are done. pending is data the
// client already sent that sits in the server's read buffer.
func pipe(client, server net.Conn, pending *bufio.Reader) {
	done := make(chan struct{}, 2)

	go func() {
		if pending != nil && pending.Buffered() > 0 {
			_, _ = io.CopyN(server, pending, int64(pending.Buffered()))
		}
		_, _ = io.Copy(server, client)
		closeWrite(server)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, server)
		closeWrite(client)
		done <- struct{}{}
	}()

	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

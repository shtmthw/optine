package harnessProxy

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mattthew/optine/internal/harnessPermissions"
)

// setup isolates the config dir and the proxy's process-wide answers, and
// returns the workspace whose lists apply.
func setup(t *testing.T) string {
	t.Helper()
	old := harnessPermissions.AuthPath
	harnessPermissions.AuthPath = filepath.Join(t.TempDir(), "auth.json")

	reset := func() {
		mu.Lock()
		sessionAllow, sessionDeny, allowAll, asker = map[string]bool{}, map[string]bool{}, false, nil
		mu.Unlock()
	}
	reset()
	t.Cleanup(func() {
		harnessPermissions.AuthPath = old
		reset()
	})

	ws := t.TempDir()
	SetWorkspace(ws)
	return ws
}

func writeList(t *testing.T, ws string, allow, deny []string) {
	t.Helper()
	data, _ := json.Marshal(domainList{Workspace: ws, Allow: allow, Deny: deny})
	p := ListPath(ws)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// recorder answers every prompt with answer and counts the prompts.
type recorder struct {
	mu     sync.Mutex
	asked  []string
	answer Answer
}

func (r *recorder) ask(hostport string, secure bool) Answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, hostport)
	return r.answer
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.asked)
}

func TestDenylistBeatsAllowlist(t *testing.T) {
	ws := setup(t)
	writeList(t, ws, []string{"both.example:443", "*.wild.example", "anyport.example"}, []string{"both.example"})

	rec := &recorder{answer: Deny}
	release := Attend(rec.ask)
	defer release()

	for target, want := range map[string]bool{
		"both.example:443":     false, // on both lists: the denylist wins
		"a.wild.example:443":   true,  // a wildcard the user wrote
		"anyport.example:8080": true,  // an entry without a port
		"wild.example:443":     false, // wildcards match subdomains only, so this is asked about
	} {
		if got, _, _ := decide(target, true); got != want {
			t.Fatalf("decide(%s) = %v, want %v", target, got, want)
		}
	}

	if rec.count() != 1 || rec.asked[0] != "wild.example:443" {
		t.Fatalf("only the unlisted host should be asked about, asked %v", rec.asked)
	}
}

// Unknown hosts are asked about; Session and No stick for the process,
// Always is saved in the workspace list, Once asks again next time.
func TestUnknownHostAsks(t *testing.T) {
	ws := setup(t)
	rec := &recorder{}
	release := Attend(rec.ask)
	defer release()

	for _, tc := range []struct {
		host   string
		answer Answer
		want   bool
	}{
		{"once.example:443", Once, true},
		{"session.example:443", Session, true},
		{"always.example:443", Always, true},
		{"no.example:443", Deny, false},
	} {
		rec.answer = tc.answer
		for i := 0; i < 2; i++ {
			if got, _, _ := decide(tc.host, true); got != tc.want {
				t.Fatalf("decide(%s) #%d = %v, want %v", tc.host, i, got, tc.want)
			}
		}
	}

	// once: asked twice; session, always, no: asked once each.
	if rec.count() != 5 {
		t.Fatalf("prompts = %v", rec.asked)
	}

	list, err := loadList(ws)
	if err != nil || len(list.Allow) != 1 || list.Allow[0] != "always.example:443" {
		t.Fatalf("always should be saved for the workspace: %+v %v", list, err)
	}
	if other, _ := loadList(t.TempDir()); len(other.Allow) != 0 {
		t.Fatalf("another workspace must not inherit the approval: %+v", other)
	}
}

// With no bash command running there is nobody to ask, so unknown hosts are
// denied; after release a late request cannot prompt.
func TestNoCommandRunningDenies(t *testing.T) {
	setup(t)
	if ok, by, _ := decide("late.example:443", false); ok || by != "policy" {
		t.Fatalf("decide with nobody to ask = %v by %s", ok, by)
	}

	rec := &recorder{answer: Once}
	Attend(rec.ask)()
	if ok, _, _ := decide("late.example:443", false); ok || rec.count() != 0 {
		t.Fatal("a request after release must not prompt")
	}
}

// /network's allow-all is for Casual Mode only; Secure Mode keeps asking,
// and the denylist still wins.
func TestAllowAllIsCasualOnly(t *testing.T) {
	ws := setup(t)
	writeList(t, ws, nil, []string{"blocked.example"})
	SetAllowAll(true)

	rec := &recorder{answer: Deny}
	release := Attend(rec.ask)
	defer release()

	if ok, by, _ := decide("any.example:443", false); !ok || by != "allow-all" {
		t.Fatalf("casual allow-all: %v %s", ok, by)
	}
	if ok, _, _ := decide("blocked.example:443", false); ok {
		t.Fatal("the denylist beats allow-all")
	}
	if ok, _, _ := decide("any.example:443", true); ok || rec.count() != 1 {
		t.Fatalf("secure mode must ignore allow-all and ask: ok=%v asked=%v", ok, rec.asked)
	}
}

func TestRefuseLocal(t *testing.T) {
	local := []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}
	if refuseLocal("rebind.example", local) == nil {
		t.Fatal("a domain resolving to loopback must be refused")
	}
	if refuseLocal("127.0.0.1", local) != nil || refuseLocal("localhost", local) != nil {
		t.Fatal("asking for the address itself is allowed")
	}
	if refuseLocal("meta.example", []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}) == nil {
		t.Fatal("link-local (cloud metadata) must be refused for a name")
	}
}

// End to end over the loopback listener: plain HTTP is forwarded once
// allowed and refused otherwise, HTTPS tunnels through CONNECT, and every
// decision is in the audit log.
func TestProxyForwardsAndAudits(t *testing.T) {
	setup(t)

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "plain ok") }))
	defer plain.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls ok") }))
	defer tlsSrv.Close()

	proxyURL, err := CasualURL()
	if err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse(proxyURL)
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(pu),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}

	rec := &recorder{answer: Deny}
	release := Attend(rec.ask)
	defer release()

	resp, err := client.Get(plain.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("denied request: status %d", resp.StatusCode)
	}

	rec.answer = Once
	for _, tc := range []struct{ url, want string }{{tlsSrv.URL, "tls ok"}} {
		resp, err := client.Get(tc.url)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.url, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != tc.want {
			t.Fatalf("GET %s = %d %q", tc.url, resp.StatusCode, body)
		}
	}

	// the plain host was denied for the session; a fresh one goes through
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "other ok") }))
	defer other.Close()
	otherURL := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	resp, err = client.Get(otherURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "other ok" {
		t.Fatalf("allowed plain HTTP = %d %q", resp.StatusCode, body)
	}

	auditPath, _ := harnessPermissions.DefaultAuditPath()
	f, err := os.Open(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var decisions []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var rec harnessPermissions.AuditRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil && strings.HasPrefix(rec.Command, "network ") {
			decisions = append(decisions, rec.Decision+" "+rec.Command)
		}
	}
	if len(decisions) != 3 || !strings.HasPrefix(decisions[0], "deny network GET") || !strings.HasPrefix(decisions[1], "allow network CONNECT") || !strings.HasPrefix(decisions[2], "allow network GET") {
		t.Fatalf("audit log network decisions = %v", decisions)
	}
}

package harnessSandbox

import (
	"bytes"
	"io"
	"slices"
	"strings"
)

// pathMap translates between the paths the user and the model know and the
// ones of a run dir, where a mirror's commands really work. The model writes
// the workspace's own absolute path, and has to read that path in what comes
// back: in a command's output, in links, and in the text files it stages.
type pathMap struct {
	in, out []pathPair // longest first
	token   string     // every path of the run dir contains it
	windows bool       // names match in any case, and \ separates them
}

type pathPair struct{ from, to string }

// newPathMap maps the workspace root to tree. Outside Windows, where Git Bash
// maps it itself, /tmp becomes tmp: the system's /tmp is shared, and out of
// the sandbox's reach.
func newPathMap(root, tree, tmp string, windows bool) pathMap {
	p := pathMap{token: runDirPrefix, windows: windows}

	p.add(root, tree)
	if !windows {
		p.add("/private/tmp", tmp)
		for i := range p.out {
			if p.out[i].to == "/private/tmp" {
				p.out[i].to = "/tmp"
			}
		}
	}

	longestFirst := func(a, b pathPair) int { return len(b.from) - len(a.from) }
	slices.SortStableFunc(p.in, longestFirst)
	slices.SortStableFunc(p.out, longestFirst)

	return p
}

// add maps host to run, in every form a path can be written.
func (p *pathMap) add(host, run string) {
	forms := unixForms
	if p.windows {
		forms = windowsForms
	}
	hosts, runs := forms(host), forms(run)
	for i := range hosts {
		p.in = append(p.in, pathPair{hosts[i], runs[i]})
		p.out = append(p.out, pathPair{runs[i], hosts[i]})
	}
	if p.windows {
		return
	}
	// macOS keeps /tmp, /var and /etc in /private; both names are in use.
	for _, i := range []int{0, 1} {
		p.in = append(p.in, pathPair{withoutPrivate(hosts[i]), runs[i]})
		p.out = append(p.out, pathPair{withoutPrivate(runs[i]), hosts[i]})
	}
}

func withoutPrivate(path string) string {
	for _, dir := range []string{"tmp", "var", "etc"} {
		if strings.HasPrefix(path+"/", "/private/"+dir+"/") {
			return strings.TrimPrefix(path, "/private")
		}
	}

	return path
}

// unixForms are p as it is and as it is typed in bash without quotes.
func unixForms(p string) []string {
	var esc strings.Builder
	for i := 0; i < len(p); i++ {
		if c := p[i]; c < 0x80 && !isNameByte(c) && !strings.ContainsRune("/.-+@%=:,", rune(c)) {
			esc.WriteByte('\\')
		}
		esc.WriteByte(p[i])
	}

	return []string{p, esc.String()}
}

// windowsForms are the ways Windows programs, Git Bash and JSON write the
// path p, such as C:\dir: C:\dir, C:/dir, /c/dir and C:\\dir.
func windowsForms(p string) []string {
	slashed := strings.ReplaceAll(p, `\`, "/")
	bash := slashed
	if len(p) >= 2 && p[1] == ':' {
		bash = "/" + strings.ToLower(p[:1]) + slashed[2:]
	}

	return []string{p, slashed, bash, strings.ReplaceAll(p, `\`, `\\`)}
}

// toRun puts the paths of the run dir into a command or a link's target. A
// match has to be a whole path: with /w/app mapped, /w/app/x is, /w/app2 and
// /old/w/app are not.
func (p pathMap) toRun(s string) string {
	return p.replace(s, p.in, func(start, end int) bool { return startsPath(s, start) && p.endsPath(s, end) })
}

// toHost puts the user's paths back. The run dir's name is random, so
// whatever contains it is a path of the run dir.
func (p pathMap) toHost(s string) string {
	if !strings.Contains(strings.ToLower(s), p.token) {
		return s
	}

	return p.replace(s, p.out, func(int, int) bool { return true })
}

func (p pathMap) replace(s string, pairs []pathPair, ok func(start, end int) bool) string {
	var out strings.Builder
	copied := 0
	for i := 0; i < len(s); {
		n := 0
		for _, pair := range pairs {
			if p.hasPrefix(s[i:], pair.from) && ok(i, i+len(pair.from)) {
				out.WriteString(s[copied:i])
				out.WriteString(pair.to)
				n = len(pair.from)
				copied = i + n
				break
			}
		}
		i += max(n, 1)
	}
	out.WriteString(s[copied:])

	return out.String()
}

func (p pathMap) hasPrefix(s, prefix string) bool {
	if len(s) < len(prefix) || s[0]|0x20 != prefix[0]|0x20 {
		return false
	}
	if p.windows {
		return strings.EqualFold(s[:len(prefix)], prefix)
	}

	return s[:len(prefix)] == prefix
}

// startsPath reports whether a path can begin at s[i]: at the start of a
// word, after = : , and the like, or as the value of a one-letter flag, as in
// -I/w/app/include.
func startsPath(s string, i int) bool {
	if i == 0 || strings.HasSuffix(s[:i], "file://") {
		return true
	}
	c := s[i-1]
	if isLetter(c) && i >= 2 && s[i-2] == '-' {
		return i == 2 || strings.IndexByte(" \t\n'\"", s[i-3]) >= 0
	}

	return !isNameByte(c) && strings.IndexByte("./\\~$}*?]-+@%", c) < 0
}

// endsPath reports whether a path name can end before s[i].
func (p pathMap) endsPath(s string, i int) bool {
	if i == len(s) {
		return true
	}
	c := s[i]
	if c == '\\' {
		return p.windows
	}

	return !isNameByte(c) && c < 0x80 && strings.IndexByte(".-+@%~$*?[{", c) < 0
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isNameByte(c byte) bool { return isLetter(c) || c == '_' || c >= '0' && c <= '9' }

// maxMappedFile bounds the files contents reads into memory. Files that name
// the directory they were made in are configuration and scripts.
const maxMappedFile = 16 << 20

// contents returns the bytes to stage for a file of size bytes in the copy.
// Tools such as cmake or venv write the absolute path of their directory into
// text files, which would be of no use in the workspace, so it is mapped
// back. Binary files are staged as they are: another length would break them.
func (p pathMap) contents(src io.Reader, size int64) (io.Reader, error) {
	if size > maxMappedFile {
		return src, nil
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(data, []byte(p.token)) && bytes.IndexByte(data, 0) < 0 {
		return strings.NewReader(p.toHost(string(data))), nil
	}

	return bytes.NewReader(data), nil
}

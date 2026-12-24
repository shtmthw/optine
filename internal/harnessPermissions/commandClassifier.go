package harnessPermissions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/shtmthw/optine/internal/platform"
	"mvdan.cc/sh/v3/syntax"
)

// Class is a bitmask of command effects.
type Class uint8

const (
	Read    Class = 1 << iota // reads files
	Write                     // creates or modifies files
	Delete                    // irreversible removal (or overwrite by mv)
	Network                   // outbound traffic
	Exec                      // runs code whose effects can't be known statically
)

// Access is one path a command touches, already resolved.
type Access struct {
	Path string // absolute, symlinks resolved
	Mode Class  // Read, Write and/or Delete
}

// Action is one simple command.
type Action struct {
	Argv  []string
	Dir   string // cwd this command runs in, after tracking cd
	Class Class
	Paths []Access
}

var homeDir, _ = os.UserHomeDir()

type spec struct {
	Class    Class
	NoPaths  bool // args are not paths (echo, pwd)
	Implicit bool // with no path args the command acts on the cwd (ls, find)
	CwdToo   bool // always add the cwd (grep: can't tell the pattern from a path)
}

// Unknown commands are treated as Exec; add entries only when needed.
var specs = map[string]spec{
	"ls":    {Class: Read, Implicit: true},
	"cat":   {Class: Read},
	"head":  {Class: Read},
	"tail":  {Class: Read},
	"wc":    {Class: Read},
	"stat":  {Class: Read},
	"file":  {Class: Read},
	"diff":  {Class: Read},
	"grep":  {Class: Read, CwdToo: true},
	"find":  {Class: Read, Implicit: true},
	"mkdir": {Class: Write},
	"touch": {Class: Write},
	"cp":    {Class: Read | Write},
	"mv":    {Class: Write | Delete},
	"rm":    {Class: Delete},
	"rmdir": {Class: Delete},
	"echo":  {NoPaths: true},
	"pwd":   {NoPaths: true},
	"true":  {NoPaths: true},
	"false": {NoPaths: true},
	"curl":  {Class: Network | Exec, NoPaths: true},
	"wget":  {Class: Network | Exec, NoPaths: true},
}

// ClassifyCommand returns one Action per simple command. An error means deny.
func ClassifyCommand(cmd, startDir string) ([]Action, error) {
	return ClassifyCommandIn(HostFS, cmd, startDir)
}

// ClassifyCommandIn is ClassifyCommand with paths resolved through fsys. In
// Secure Mode fsys is the sandbox's view, so a directory that exists only in
// the staged changes can still be cd'd into.
func ClassifyCommandIn(fsys FS, cmd, startDir string) ([]Action, error) {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	f, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if len(f.Stmts) == 0 {
		return nil, errors.New("empty command")
	}

	dir, err := resolvePathIn(fsys, startDir, ".")
	if err != nil {
		return nil, err
	}
	var all []Action
	for _, st := range f.Stmts {
		acts, newDir, err := classifyStmt(fsys, st, dir)
		if err != nil {
			return nil, err
		}
		all = append(all, acts...)
		dir = newDir
	}
	return all, nil
}

// classifyStmt supports simple commands, &&, ||, pipes and redirects.
// Everything else is rejected so the caller can deny it.
func classifyStmt(fsys FS, st *syntax.Stmt, dir string) ([]Action, string, error) {
	if st.Background || st.Coprocess {
		return nil, dir, errors.New("background commands are not supported")
	}
	rclass, rpaths, err := classifyRedirs(fsys, st.Redirs, dir)
	if err != nil {
		return nil, dir, err
	}

	switch c := st.Cmd.(type) {
	case nil: // only redirects, like `> file`
		if rclass == 0 && len(rpaths) == 0 {
			return nil, dir, nil
		}
		return []Action{{Dir: dir, Class: rclass, Paths: rpaths}}, dir, nil

	case *syntax.CallExpr:
		act, newDir, err := classifyCall(fsys, c, dir)
		if err != nil {
			return nil, dir, err
		}
		act.Class |= rclass
		act.Paths = append(act.Paths, rpaths...)
		return []Action{act}, newDir, nil

	case *syntax.BinaryCmd:
		if len(st.Redirs) > 0 {
			return nil, dir, errors.New("redirect on a compound command is not supported")
		}
		switch c.Op {
		case syntax.AndStmt, syntax.OrStmt:
			left, d1, err := classifyStmt(fsys, c.X, dir)
			if err != nil {
				return nil, dir, err
			}
			right, d2, err := classifyStmt(fsys, c.Y, d1)
			if err != nil {
				return nil, dir, err
			}
			if c.Op == syntax.OrStmt && d2 != d1 {
				return nil, dir, errors.New("cd on the right side of || is not supported")
			}
			return append(left, right...), d2, nil

		case syntax.Pipe, syntax.PipeAll:
			// every stage is its own process, a cd in one doesn't carry over
			left, _, err := classifyStmt(fsys, c.X, dir)
			if err != nil {
				return nil, dir, err
			}
			right, _, err := classifyStmt(fsys, c.Y, dir)
			if err != nil {
				return nil, dir, err
			}
			return append(left, right...), dir, nil
		}
		return nil, dir, fmt.Errorf("unsupported operator %v", c.Op)
	}
	return nil, dir, fmt.Errorf("unsupported construct %T", st.Cmd)
}

func classifyCall(fsys FS, c *syntax.CallExpr, dir string) (Action, string, error) {
	act := Action{Dir: dir}

	// FOO=bar cmd can change behavior (PATH, LD_PRELOAD...), so no assignments
	if len(c.Assigns) > 0 {
		return act, dir, errors.New("variable assignments are not supported")
	}
	if len(c.Args) == 0 {
		return act, dir, errors.New("empty command")
	}

	words := make([]word, len(c.Args))
	act.Argv = make([]string, len(c.Args))
	for i, a := range c.Args {
		w, err := evalWord(a)
		if err != nil {
			return act, dir, err
		}
		words[i] = w
		act.Argv[i] = w.Text
	}
	name := act.Argv[0]
	if words[0].GlobAt >= 0 {
		return act, dir, errors.New("glob in command name")
	}
	// shopt can turn on dotglob, after which "cat *" reads .env; the glob
	// checks in wordPath assume bash's defaults.
	if name == "shopt" || ((name == "builtin" || name == "command") && slices.Contains(act.Argv[1:], "shopt")) {
		return act, dir, errors.New("shopt is not supported, it changes how globs expand")
	}

	// cd: the only command that changes our tracked dir
	if name == "cd" {
		if len(words) != 2 || strings.HasPrefix(act.Argv[1], "-") || words[1].GlobAt >= 0 {
			return act, dir, errors.New("cd needs exactly one plain path")
		}
		target, err := resolvePathIn(fsys, dir, act.Argv[1])
		if err != nil {
			return act, dir, err
		}
		if fi, err := statIn(fsys, target); err != nil || !fi.IsDir() {
			return act, dir, fmt.Errorf("cd target %q is not an existing directory", target)
		}
		act.Class = Read
		act.Paths = []Access{{Path: target, Mode: Read}}
		return act, target, nil
	}

	// ./script or /usr/bin/x: we match on the typed name, so a path is never "ls"
	if strings.Contains(filepath.ToSlash(name), "/") {
		p, err := resolvePathIn(fsys, dir, name)
		if err != nil {
			return act, dir, err
		}
		act.Class = Exec
		act.Paths = []Access{{Path: p, Mode: Read}}
		return act, dir, nil
	}

	sp, ok := specs[name]
	if !ok {
		act.Class = Exec
		return act, dir, nil
	}
	act.Class = sp.Class
	if sp.NoPaths {
		return act, dir, nil
	}

	var pathWords, readWords []word
	args := words[1:]
	if name == "grep" && platform.BackslashPaths {
		args = withoutGrepPattern(args)
	}
	if name == "find" {
		starts, expr := splitFind(args)
		if runtime.GOOS == "darwin" {
			starts, expr = splitBSDFind(args)
		}
		pathWords = starts
		for i, w := range expr {
			switch w.Text {
			case "-delete":
				act.Class |= Delete
			case "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				act.Class |= Exec
			case "-files0-from": // reads the next word's file, and errors echo its contents
				if i+1 < len(expr) {
					readWords = append(readWords, expr[i+1])
				}
			}
		}
	} else {
		var err error
		pathWords, err = pathArgs(args)
		if err != nil {
			return act, dir, err
		}
	}

	mode := act.Class &^ (Network | Exec)
	for _, w := range pathWords {
		p, err := wordPath(fsys, dir, w)
		if err != nil {
			return act, dir, err
		}
		act.Paths = append(act.Paths, Access{Path: p, Mode: mode})
	}
	for _, w := range readWords {
		p, err := wordPath(fsys, dir, w)
		if err != nil {
			return act, dir, err
		}
		act.Paths = append(act.Paths, Access{Path: p, Mode: Read})
	}
	if sp.CwdToo || (sp.Implicit && len(pathWords) == 0) {
		act.Paths = append(act.Paths, Access{Path: dir, Mode: mode})
	}
	return act, dir, nil
}

// pathArgs treats every non-flag argument as a path. It may over-count, but
// never drops one.
func pathArgs(args []word) ([]word, error) {
	var out []word
	afterDD := false
	for _, a := range args {
		if !afterDD && a.Text == "--" {
			afterDD = true
			continue
		}
		if !afterDD && strings.HasPrefix(a.Text, "-") && len(a.Text) > 1 {
			if strings.Contains(filepath.ToSlash(a.Text), "/") {
				return nil, fmt.Errorf("flag %q contains a path, pass it as a separate argument", a.Text)
			}
			// diff --from-file=.env opens the file without a path argument.
			// Exclude flags only narrow what is read, so they may name one.
			if mentionsSensitive(a.Text) && !strings.HasPrefix(a.Text, "--exclude=") && !strings.HasPrefix(a.Text, "--exclude-dir=") {
				return nil, fmt.Errorf("flag %q names a sensitive path", a.Text)
			}
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// splitFind separates the start paths from the expression.
func splitFind(args []word) (starts, expr []word) {
	i := 0
	for i < len(args) && (args[i].Text == "-H" || args[i].Text == "-L" || args[i].Text == "-P") {
		i++
	}
	for i < len(args) {
		t := args[i].Text
		if strings.HasPrefix(t, "-") || t == "(" || t == ")" || t == "!" || t == "," {
			break
		}
		starts = append(starts, args[i])
		i++
	}
	return starts, args[i:]
}

// splitBSDFind is splitFind for macOS's find, which takes more options before
// its paths than GNU find does. They can be joined (-xs), and -f names a path.
func splitBSDFind(args []word) (starts, expr []word) {
	i := 0
	for i < len(args) && len(args[i].Text) > 1 && args[i].Text[0] == '-' {
		opts := args[i].Text[1:]
		i++
		if opts == "-" {
			break
		}
		switch opts = strings.TrimLeft(opts, "EHLPXdsx"); {
		case opts == "":
		case opts[0] != 'f': // not an option: find itself refuses it
			return starts, args[i-1:]
		case len(opts) > 1: // -f/etc
			starts = append(starts, word{Text: opts[1:], GlobAt: -1})
		case i < len(args): // -f /etc
			starts = append(starts, args[i])
			i++
		}
	}

	more, expr := splitFind(args[i:])
	return append(starts, more...), expr
}

// withoutGrepPattern drops the patterns from grep's arguments where a
// backslash separates paths. There, pathArgs would take 'process\.env' for the
// file .env in the directory process, and '\bword' for a file at the root of
// the drive. Only patterns that can be misread that way are dropped, and only
// when every flag is one whose meaning is certain; otherwise all arguments are
// kept and checked as paths, as they are everywhere else.
func withoutGrepPattern(args []word) []word {
	const plain = "EFGPHLRTUVZabchilnoqrsuvwxyz0123456789"

	var kept, operands []word
	explicit := false // a -e gives the pattern, so every operand is a file
	for i := 0; i < len(args); i++ {
		t := args[i].Text
		switch {
		case strings.HasPrefix(t, "--include=") || strings.HasPrefix(t, "--exclude=") || strings.HasPrefix(t, "--exclude-dir=") || strings.HasPrefix(t, "--color"):
			kept = append(kept, args[i])
		case strings.HasPrefix(t, "--"):
			return args
		case strings.HasPrefix(t, "-") && len(t) > 1:
			rest := strings.TrimLeft(t[1:], plain)
			kept = append(kept, args[i])
			if rest == "" || (strings.Contains("ABCm", rest[:1]) && len(rest) > 1 && strings.Trim(rest[1:], "0123456789") == "") {
				continue // -rn, -A3
			}
			if !strings.Contains("eABCm", rest) {
				return args
			}
			if i++; i == len(args) {
				return args
			}
			if rest == "e" {
				explicit = true
				if misreadPattern(args[i]) {
					continue
				}
			}
			kept = append(kept, args[i])
		default:
			operands = append(operands, args[i])
		}
	}
	if !explicit && len(operands) > 0 && misreadPattern(operands[0]) {
		operands = operands[1:]
	}
	return append(kept, operands...)
}

func misreadPattern(w word) bool {
	return w.GlobAt < 0 && (strings.Contains(w.Text, `\`) || strings.HasPrefix(w.Text, "//"))
}

func classifyRedirs(fsys FS, rs []*syntax.Redirect, dir string) (Class, []Access, error) {
	var class Class
	var paths []Access
	for _, r := range rs {
		var mode Class
		switch r.Op {
		case syntax.RdrIn:
			mode = Read
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll:
			mode = Write
		case syntax.RdrInOut:
			mode = Read | Write
		case syntax.DplIn, syntax.DplOut:
			w, err := evalWord(r.Word)
			if err != nil {
				return 0, nil, err
			}
			if isFD(w.Text) { // 2>&1, >&-
				continue
			}
			mode = Write // >&file
		default: // heredocs and here-strings
			return 0, nil, errors.New("heredocs and here-strings are not supported, use redirects (>, >>) with plain commands instead")
		}

		w, err := evalWord(r.Word)
		if err != nil {
			return 0, nil, err
		}
		if w.GlobAt < 0 && w.Text == "/dev/null" {
			continue
		}
		p, err := wordPath(fsys, dir, w)
		if err != nil {
			return 0, nil, err
		}
		if platform.IsDevice(p) { // bash would create an undeletable file
			return 0, nil, fmt.Errorf("%q is a device name on Windows, not a file; use /dev/null to discard output", w.Text)
		}
		if w.GlobAt >= 0 {
			return 0, nil, errors.New("glob in redirect target")
		}
		if p == "/dev/null" { // 2>/dev/null is everywhere, not worth a prompt
			continue
		}
		class |= mode
		paths = append(paths, Access{Path: p, Mode: mode})
	}
	return class, paths, nil
}

func isFD(s string) bool {
	if s == "-" {
		return true
	}
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// word is one shell word after quote removal.
type word struct {
	Text   string
	GlobAt int // index in Text of the first unquoted * ? [ , or -1
}

// evalWord resolves literals, quotes and a leading ~. Other expansions are
// rejected because their result cannot be known statically.
func evalWord(w *syntax.Word) (word, error) {
	var sb strings.Builder
	globAt := -1

	for i, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit: // unquoted text, value is raw source (escapes still in it)
			s := p.Value
			if i == 0 && strings.HasPrefix(s, "~") {
				if s != "~" && !strings.HasPrefix(s, "~/") {
					return word{}, errors.New("~user is not supported")
				}
				if homeDir == "" {
					return word{}, errors.New("no home dir for ~")
				}
				sb.WriteString(homeDir)
				s = s[1:]
			}
			for j := 0; j < len(s); j++ {
				ch := s[j]
				switch {
				case ch == '\\' && j+1 < len(s): // escaped char is literal
					j++
					sb.WriteByte(s[j])
					continue
				case ch == '{' && !(j+1 < len(s) && s[j+1] == '}'): // {} is fine (find -exec)
					return word{}, errors.New("brace expansion is not supported")
				case (ch == '*' || ch == '?' || ch == '[') && globAt < 0:
					globAt = sb.Len()
				}
				sb.WriteByte(ch)
			}

		case *syntax.SglQuoted:
			if p.Dollar { // $'..' has escape sequences we don't decode
				return word{}, errors.New("$'..' strings are not supported")
			}
			sb.WriteString(p.Value)

		case *syntax.DblQuoted:
			if p.Dollar {
				return word{}, errors.New(`$".." strings are not supported`)
			}
			for _, q := range p.Parts {
				lit, ok := q.(*syntax.Lit)
				if !ok { // $var, $(..), `..` inside quotes
					return word{}, fmt.Errorf("unsupported expansion %T", q)
				}
				s := lit.Value
				for j := 0; j < len(s); j++ {
					// inside "..", backslash only escapes $ ` " \
					if s[j] == '\\' && j+1 < len(s) && strings.IndexByte("$`\"\\", s[j+1]) >= 0 {
						j++
					}
					sb.WriteByte(s[j])
				}
			}

		default:
			return word{}, fmt.Errorf("unsupported expansion %T", part)
		}
	}
	return word{Text: sb.String(), GlobAt: globAt}, nil
}

// wordPath resolves a word to the path the policy should check. For a glob it
// returns the directory before the first glob character.
func wordPath(fsys FS, dir string, w word) (string, error) {
	if w.GlobAt < 0 {
		return resolvePathIn(fsys, dir, w.Text)
	}
	text := filepath.ToSlash(w.Text)
	if strings.Contains(text[w.GlobAt:], "..") {
		return "", errors.New("glob containing .. is not supported")
	}
	prefix := text[:w.GlobAt]
	if err := globReachesSensitive(text[strings.LastIndex(prefix, "/")+1:]); err != nil {
		return "", err
	}
	base := "."
	if i := strings.LastIndex(prefix, "/"); i == 0 {
		base = "/"
	} else if i > 0 {
		base = prefix[:i]
	}
	return resolvePathIn(fsys, dir, base)
}

// globReachesSensitive checks the part of a glob from the segment holding the
// first glob character on. The policy only sees the directory before the glob,
// so without this, "cat .e*" or "cat */.env" would read .env unchecked.
//
// Every sensitive name starts with a dot, and with bash's default options a
// pattern only matches a dotfile when its segment starts with a literal dot
// ("?env" and "[.]env" do not match .env). Those defaults hold because
// CleanEnv drops BASHOPTS and GLOBIGNORE, and shopt is rejected. So any glob
// segment starting with "." is refused, even ".git*": failing closed is
// simpler than deciding which patterns could match ".env*".
func globReachesSensitive(tail string) error {
	for _, seg := range strings.Split(tail, "/") {
		if !strings.ContainsAny(seg, "*?[") {
			if IsSensitive(seg) {
				return fmt.Errorf("glob reaches the sensitive name %q", seg)
			}
			continue
		}
		if strings.HasPrefix(seg, ".") {
			return fmt.Errorf("glob %q could match a sensitive dotfile such as .env; name the files explicitly, or quote the pattern if it is not a path", seg)
		}
	}
	return nil
}

// resolvePath makes p absolute and resolves symlinks, including the deepest
// existing ancestor of a path that does not exist yet. A dangling or looping
// symlink is an error so a write cannot escape the approved directory.
//
// Known gap: filepath.Clean handles "link/.." lexically, while the kernel
// follows the link first.
func resolvePath(dir, p string) (string, error) {
	return resolvePathIn(HostFS, dir, p)
}

// resolvePathIn is resolvePath through fsys.
func resolvePathIn(fsys FS, dir, p string) (string, error) {
	p, err := platform.BashPath(dir, p)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	p = filepath.Clean(p)

	cur, rest := p, ""
	for {
		if real, err := fsys.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest), nil
		}
		if _, err := fsys.Lstat(cur); err == nil {
			return "", fmt.Errorf("cannot resolve %q (dangling or looping symlink?)", cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur { // reached "/" and even that failed, don't loop forever
			return "", fmt.Errorf("cannot resolve %q", p)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

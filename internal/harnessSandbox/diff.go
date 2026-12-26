package harnessSandbox

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shtmthw/optine/internal/platform"
)

const (
	maxDiffBytes = 1 << 20 // larger files are summarised, not diffed
	maxDiffLines = 400     // lines of one diff shown in the review
	maxDiffCells = 4_000_000
	diffContext  = 3
)

// Show describes c for the review. notes are one-line facts (a directory,
// a symlink target, a mode change, a binary or very large file); diff is the
// unified hunks of what the workspace has now ("-" lines, read at this
// moment) against what the agent staged ("+" lines). A line the user added
// to the workspace after the agent's copy shows as removed, so the user sees
// what a merge would overwrite.
func (sb *Sandbox) Show(c Change) (notes, diff []string) {
	sb.mu.Lock()
	defer sb.mu.Unlock()

	switch {
	case c.Dir:
		switch c.Kind {
		case Added:
			return []string{fmt.Sprintf("new empty directory, mode %04o", c.NewMode.Perm())}, nil
		case Deleted:
			return []string{"directory deleted"}, nil
		}
		return []string{fmt.Sprintf("directory mode %04o -> %04o", c.OldMode.Perm(), c.NewMode.Perm())}, nil

	case c.Special:
		return []string{"special file (fifo, socket or device); it cannot be merged"}, nil
	}

	// The workspace's symlink, when the change deletes or replaces one.
	oldLink, wasLink := "", false
	if fi, err := sb.lstatA(filepath.FromSlash(c.Path)); err == nil && platform.IsLink(filepath.Join(sb.Root, filepath.FromSlash(c.Path)), fi) {
		target, err := os.Readlink(filepath.Join(sb.Root, filepath.FromSlash(c.Path)))
		oldLink, wasLink = target, err == nil
	}

	switch {
	case c.Link != "":
		note := "symlink -> " + c.Link
		if wasLink {
			note += " (was -> " + oldLink + ")"
		}
		return []string{note}, nil
	case wasLink && c.Kind == Deleted:
		return []string{"symlink -> " + oldLink + " deleted"}, nil
	case wasLink:
		notes = append(notes, "replaces the symlink -> "+oldLink)
	}

	if c.OldMode != 0 && c.NewMode != 0 && c.OldMode != c.NewMode {
		notes = append(notes, fmt.Sprintf("mode %04o -> %04o", c.OldMode.Perm(), c.NewMode.Perm()))
	}
	if c.Kind == ModeOnly {
		return append(notes, "content unchanged"), nil
	}

	var oldData, newData []byte
	if c.Kind != Added {
		oldData, _ = sb.readA(c.Path)
	}
	if c.Kind != Deleted {
		if host, err := sb.FS().(view).hostPath(filepath.Join(sb.Root, filepath.FromSlash(c.Path))); err == nil {
			newData, _ = os.ReadFile(host)
		}
	}

	more, diff := diffText(oldData, newData)
	return append(notes, more...), diff
}

// readA reads the workspace's regular file at rel without following links.
func (sb *Sandbox) readA(rel string) ([]byte, error) {
	fi, err := sb.lstatA(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}

	return os.ReadFile(filepath.Join(sb.Root, filepath.FromSlash(rel)))
}

// diffText is the unified hunks of two texts, cut at maxDiffLines, or a note
// instead for binary or very large content.
func diffText(oldData, newData []byte) (notes, hunks []string) {
	if isBinary(oldData) || isBinary(newData) {
		return []string{fmt.Sprintf("binary file, %d -> %d bytes", len(oldData), len(newData))}, nil
	}
	if len(oldData) > maxDiffBytes || len(newData) > maxDiffBytes {
		return []string{fmt.Sprintf("large file, %d -> %d bytes; not diffed, open it to read it", len(oldData), len(newData))}, nil
	}
	if len(oldData) == 0 && len(newData) == 0 {
		return []string{"empty file"}, nil
	}

	// A missing final newline only matters when there is a version to
	// compare it with.
	mark := len(oldData) > 0 && len(newData) > 0
	ops := diffLines(splitLines(oldData, mark), splitLines(newData, mark))

	var out []string
	// Hunks: runs of changes with diffContext lines of context around them.
	for i := 0; i < len(ops); {
		if ops[i].kind == ' ' {
			i++
			continue
		}
		start := max(i-diffContext, 0)
		end := i
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			run := end
			for run < len(ops) && ops[run].kind == ' ' {
				run++
			}
			if run-end > 2*diffContext || run == len(ops) {
				end = min(end+diffContext, len(ops))
				break
			}
			end = run
		}

		oldStart, newStart, oldN, newN := 0, 0, 0, 0
		for k := 0; k < start; k++ {
			if ops[k].kind != '+' {
				oldStart++
			}
			if ops[k].kind != '-' {
				newStart++
			}
		}
		for k := start; k < end; k++ {
			if ops[k].kind != '+' {
				oldN++
			}
			if ops[k].kind != '-' {
				newN++
			}
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart+1, oldN, newStart+1, newN))
		for k := start; k < end; k++ {
			out = append(out, string(ops[k].kind)+ops[k].text)
		}
		i = end
	}

	if len(out) > maxDiffLines {
		more := len(out) - maxDiffLines
		out = append(out[:maxDiffLines], fmt.Sprintf("... %d more diff lines not shown", more))
	}

	return nil, out
}

type diffOp struct {
	kind byte // ' ', '-' or '+'
	text string
}

// diffLines is a line diff by longest common subsequence, after trimming the
// common head and tail. Past maxDiffCells it falls back to a full
// replacement of the middle.
func diffLines(a, b []string) []diffOp {
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}

	var ops []diffOp
	for _, l := range a[:head] {
		ops = append(ops, diffOp{' ', l})
	}

	ma, mb := a[head:len(a)-tail], b[head:len(b)-tail]
	if len(ma)*len(mb) > maxDiffCells {
		for _, l := range ma {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range mb {
			ops = append(ops, diffOp{'+', l})
		}
	} else {
		ops = append(ops, lcsOps(ma, mb)...)
	}

	for _, l := range a[len(a)-tail:] {
		ops = append(ops, diffOp{' ', l})
	}

	return ops
}

func lcsOps(a, b []string) []diffOp {
	n, m := len(a), len(b)
	w := m + 1
	lcs := make([]int32, (n+1)*w)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
			} else {
				lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
			}
		}
	}

	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}

	return ops
}

func splitLines(data []byte, markNoNewline bool) []string {
	if len(data) == 0 {
		return nil
	}
	s := string(data)
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		switch {
		case strings.HasSuffix(l, "\n"):
			lines[i] = strings.TrimSuffix(l, "\n")
		case markNoNewline:
			lines[i] = l + "  (no newline at end of file)"
		}
	}

	return lines
}

func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0
}

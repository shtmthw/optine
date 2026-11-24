package harnessTools

import (
	"strconv"
	"strings"
)

// The EDIT_OK and WRITE_OK results are written by FormatEditResult and
// FormatWriteResult. The model reads them as text; the interface reads them
// back with the parsers below to draw the file views. Both directions live in
// this package so the format has one owner.

// EditResult is a parsed EDIT_OK block.
type EditResult struct {
	Path        string
	Dir         string
	File        string
	LinesRange  string
	StartLine   int
	EndLine     int
	NewCount    int
	BytesBefore int
	BytesAfter  int
	OldText     []string
	NewText     []string
	Footer      string
}

// WriteResult is a parsed WRITE_OK block.
type WriteResult struct {
	Path   string
	Dir    string
	File   string
	Lines  int
	Bytes  int
	Text   []string
	Footer string
}

// ResultPath returns the file tool that wrote result and the path it names,
// from the first line alone, so a cut or unusual body still yields the path.
func ResultPath(result string) (tool, path string, ok bool) {
	line, _, _ := strings.Cut(result, "\n")

	var rest string
	switch {
	case strings.HasPrefix(line, "EDIT_OK path="):
		tool, rest = "edit_file", strings.TrimPrefix(line, "EDIT_OK path=")
	case strings.HasPrefix(line, "WRITE_OK path="):
		tool, rest = "write_file", strings.TrimPrefix(line, "WRITE_OK path=")
	default:
		return "", "", false
	}

	path, _, found := strings.Cut(rest, " dir=")
	if !found || path == "" {
		return "", "", false
	}

	return tool, path, true
}

// splitOKHeadline strips the "TAG " prefix from a result's first line and
// pulls path/dir/file off the front, returning the rest for kind-specific
// parsing.
func splitOKHeadline(line, tag string) (path, dir, file, rest string, ok bool) {
	rest, ok = strings.CutPrefix(line, tag+" ")
	if !ok || !strings.HasPrefix(rest, "path=") {
		return "", "", "", "", false
	}

	fields := make([]string, 0, 3)
	for _, sep := range []string{" dir=", " file=", " lines="} {
		value, after, found := strings.Cut(rest, sep)
		if !found {
			return "", "", "", "", false
		}
		fields = append(fields, value)
		rest = after
	}

	return strings.TrimPrefix(fields[0], "path="), fields[1], fields[2], rest, true
}

// cutBefore splits s at the first sep and parses the part before it.
func cutBefore(s, sep string) (n int, rest string, ok bool) {
	before, after, found := strings.Cut(s, sep)
	if !found {
		return 0, "", false
	}
	n, err := strconv.Atoi(before)

	return n, after, err == nil
}

// splitFooter separates the closing line (the last line after from that
// starts with prefix) from the body lines between from and it.
func splitFooter(lines []string, from int, prefix string) (body []string, footer string) {
	for i := len(lines) - 1; i > from; i-- {
		if strings.HasPrefix(lines[i], prefix) {
			return lines[from+1 : i], lines[i]
		}
	}

	return lines[from+1:], ""
}

// trimBody drops a trailing truncation marker line, then the blank lines
// left at the end of a block.
func trimBody(body []string, marker string) []string {
	if len(body) > 0 && strings.HasPrefix(body[len(body)-1], marker) {
		body = body[:len(body)-1]
	}
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
	}

	return body
}

// ParseEditResult reads an EDIT_OK block. ok is false for any other text.
func ParseEditResult(content string) (*EditResult, bool) {
	if !strings.HasPrefix(content, "EDIT_OK ") {
		return nil, false
	}
	lines := strings.Split(content, "\n")
	if len(lines) < 5 {
		return nil, false
	}

	info := &EditResult{}
	var rest string
	var ok bool
	if info.Path, info.Dir, info.File, rest, ok = splitOKHeadline(lines[0], "EDIT_OK"); !ok {
		return nil, false
	}

	if info.LinesRange, rest, ok = strings.Cut(rest, " (new "); !ok {
		return nil, false
	}
	if info.NewCount, rest, ok = cutBefore(rest, " lines) bytes="); !ok {
		return nil, false
	}
	if info.BytesBefore, rest, ok = cutBefore(rest, "->"); !ok {
		return nil, false
	}
	var err error
	if info.BytesAfter, err = strconv.Atoi(rest); err != nil {
		return nil, false
	}
	var end string
	if info.StartLine, end, ok = cutBefore(info.LinesRange, "-"); !ok {
		return nil, false
	}
	if info.EndLine, err = strconv.Atoi(end); err != nil {
		return nil, false
	}

	oldHdr, newHdr := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(l, "--- old") {
			oldHdr = i
		} else if strings.HasPrefix(l, "+++ new (starts line ") {
			newHdr = i
			break
		}
	}
	if oldHdr < 0 || newHdr < 0 {
		return nil, false
	}

	// trimBody also drops the blank line left before +++.
	info.OldText = trimBody(lines[oldHdr+1:newHdr], "[old truncated")

	newBody, footer := splitFooter(lines, newHdr, "This has been changed")
	info.NewText = trimBody(newBody, "[new truncated")
	info.Footer = footer

	return info, true
}

// ParseWriteResult reads a WRITE_OK block. ok is false for any other text.
func ParseWriteResult(content string) (*WriteResult, bool) {
	if !strings.HasPrefix(content, "WRITE_OK ") {
		return nil, false
	}
	lines := strings.Split(content, "\n")
	if len(lines) < 4 {
		return nil, false
	}

	info := &WriteResult{}
	var rest string
	var ok bool
	if info.Path, info.Dir, info.File, rest, ok = splitOKHeadline(lines[0], "WRITE_OK"); !ok {
		return nil, false
	}

	if info.Lines, rest, ok = cutBefore(rest, " bytes="); !ok {
		return nil, false
	}
	var err error
	if info.Bytes, err = strconv.Atoi(rest); err != nil {
		return nil, false
	}

	hdr := -1
	for i, l := range lines {
		if l == "--- content:" {
			hdr = i
			break
		}
	}
	if hdr < 0 {
		return nil, false
	}

	body, footer := splitFooter(lines, hdr, "This file was created")
	info.Text = trimBody(body, "[content truncated")
	info.Footer = footer

	return info, true
}

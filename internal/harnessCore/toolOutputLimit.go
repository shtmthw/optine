package harnessCore

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/harnessTools"
	"github.com/shtmthw/optine/internal/platform"
)

// The results of one response may take toolResultsWindowShare percent of the
// window together, counted at 3 bytes a token (code and logs tokenize dense).
// Each oversized result keeps at least minToolResultShare bytes.
const (
	toolResultCharsPerToken = 3
	toolResultsWindowShare  = 25
	minToolResultShare      = 1000
)

func toolResultsBudget(contextLimit int) int {
	if contextLimit <= 0 {
		contextLimit = harnessSession.DefaultContextLimit
	}

	return contextLimit * toolResultsWindowShare / 100 * toolResultCharsPerToken
}

// limitExempt: edit_file and write_file results are small already, and the
// interface parses them back to draw the file views.
func limitExempt(tool string) bool {
	return tool == "edit_file" || tool == "write_file"
}

// limitToolResults makes sure any tool result never end up overflowing the current models context window
func limitToolResults(sess *harnessSession.Session, calls []harnessSession.ToolCall, results []string) []string {
	out := slices.Clone(results)

	var cut []int
	total := 0
	for i := range results {
		if i < len(calls) && limitExempt(calls[i].Name) {
			continue
		}
		cut = append(cut, i)
		total += len(results[i])
	}

	budget := toolResultsBudget(sess.ContextLimit)
	if total <= budget {
		return out
	}

	// Smallest first: results within an even share of what is left stay
	// whole; the rest split the remainder.
	slices.SortStableFunc(cut, func(a, b int) int { return len(results[a]) - len(results[b]) })

	remaining := budget
	for k, i := range cut {
		share := remaining / (len(cut) - k)
		if len(results[i]) <= share {
			remaining -= len(results[i])
			continue
		}

		share = max(share, minToolResultShare)
		for _, j := range cut[k:] {
			call := harnessSession.ToolCall{}
			if j < len(calls) {
				call = calls[j]
			}
			out[j] = fitToolResult(sess, call, results[j], share)
		}

		break
	}

	return out
}

// fitToolResult cuts one result to limit bytes: read_file is paged by line,
// anything else is saved in full and shown by its start and end.
func fitToolResult(sess *harnessSession.Session, call harnessSession.ToolCall, result string, limit int) string {
	if len(result) <= limit {
		return result
	}

	if call.Name == "read_file" {
		if paged, ok := pageReadFile(call.Arguments, result, limit); ok {
			return paged
		}

		// A line too long to page; saved output is not saved a second time.
		if path, ok := call.Arguments["path"].(string); ok && insideSavedToolOutput(path) {
			return headAndTail(result, limit, func(head, tail int) string {
				return fmt.Sprintf("\n[... read_file output was %d bytes; this shows its first %d and last %d. Its lines are too long to read with read_file, so use bash to read parts of %s, for example with fold, cut or grep ...]\n", len(result), head, tail, path)
			})
		}
	}

	path, err := saveToolOutput(sess, call.Name, result)

	return headAndTail(result, limit, func(head, tail int) string {
		lines := strings.Count(strings.TrimSuffix(result, "\n"), "\n") + 1
		if err != nil {
			return fmt.Sprintf("\n[... %s output was %d bytes in %d lines, too large for the context window; this shows its first %d and last %d bytes. The rest could not be saved: %v ...]\n", toolLabel(call.Name), len(result), lines, head, tail, err)
		}

		return fmt.Sprintf("\n[... %s output was %d bytes in %d lines, too large for the context window; this shows its first %d and last %d bytes. The full output is saved at %s: read it with read_file and start_line/end_line, or grep it with bash, to see the rest ...]\n", toolLabel(call.Name), len(result), lines, head, tail, path)
	})
}

func insideSavedToolOutput(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if real, err := platform.EvalSymlinks(abs); err == nil {
		abs = real
	}

	return harnessPermissions.InsideSavedToolOutput(abs)
}

// toolLabel caps the model-chosen tool name so the note stays small.
func toolLabel(tool string) string {
	if tool == "" {
		return "tool"
	}
	if len(tool) > 64 {
		return tool[:runeStart(tool, 64, -1)] + "..."
	}

	return tool
}

const readFilePageNote = "\n[read_file: showing lines %d-%d; the rest was left out to fit the context window, call read_file again with start_line=%d to read on]\n"

// pageReadFile cuts a read_file result at the last whole line that fits, with
// a note giving the start_line to read on from. It fails if no line fits.
func pageReadFile(arguments map[string]any, result string, limit int) (string, bool) {
	start, _, err := harnessTools.ReadFileArgs(arguments)
	if err != nil {
		return "", false
	}

	// Replace read_file's own paging note, if any.
	body, footer := result, ""
	if i := strings.LastIndex(result, "\n[read_file: "); i >= 0 && strings.HasSuffix(result, "]\n") && !strings.Contains(result[i+1:len(result)-1], "\n") {
		body, footer = result[:i], result[i:]
	}

	widest := len(fmt.Sprintf(readFilePageNote, start+len(body), start+len(body), start+len(body)))
	room := limit - max(widest, len(footer))
	if room <= 0 || room >= len(body) {
		return "", false
	}

	end := strings.LastIndexByte(body[:room], '\n')
	if end < 0 {
		return "", false
	}

	kept := body[:end+1]
	last := start + strings.Count(kept, "\n") - 1

	return kept + fmt.Sprintf(readFilePageNote, start, last, last+1), true
}

// headAndTail cuts s to limit bytes: its start, note(head, tail), its end.
// Cuts fall on a nearby line break and never inside a UTF-8 character.
func headAndTail(s string, limit int, note func(head, tail int) string) string {
	room := limit - len(note(len(s), len(s)))
	if room <= 0 {
		return note(0, 0)
	}

	head := runeStart(s, room*3/5, -1)
	if nl := strings.LastIndexByte(s[:head], '\n'); nl >= head/2 {
		head = nl + 1
	}

	tail := runeStart(s, len(s)-(room-head), +1)
	if nl := strings.IndexByte(s[tail:], '\n'); nl >= 0 && nl < (len(s)-tail)/2 {
		tail += nl + 1
	}

	return s[:head] + note(head, len(s)-tail) + s[tail:]
}

// runeStart moves i by dir (-1 or +1) to the nearest UTF-8 character start.
func runeStart(s string, i, dir int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i += dir
	}

	return i
}

// saveToolOutput saves output under savedToolOutput/<session>/, named after
// the current message so a rewind can remove it, and returns the path.
func saveToolOutput(sess *harnessSession.Session, tool, output string) (string, error) {
	return saveOutput(sess, sess.TotalUserMessages, tool, output)
}

func saveOutput(sess *harnessSession.Session, number int, name, output string) (string, error) {
	root := harnessPermissions.SavedToolOutputRoot()
	if root == "" {
		return "", errors.New("the optine config folder is unavailable")
	}

	dir := filepath.Join(root, safeFileName(sess.UID, "session"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	f, err := os.CreateTemp(dir, fmt.Sprintf("m%d-%s-*.txt", number, safeFileName(name, "tool")))
	if err != nil {
		return "", err
	}

	if _, err := f.WriteString(output); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}

	return f.Name(), nil
}

// limitUserMessage cuts a message over a quarter of the window down like a
// large tool result, saving it in full. One that cannot be saved is sent
// whole rather than lose what the user wrote.
func limitUserMessage(sess *harnessSession.Session, message string) string {
	limit := toolResultsBudget(sess.ContextLimit)
	if len(message) <= limit {
		return message
	}

	// Not appended yet, so its number is one ahead.
	path, err := saveOutput(sess, sess.TotalUserMessages+1, "message", message)
	if err != nil {
		log.Printf("Your message is %d bytes, more than a quarter of the model's context window, and could not be saved to send it shortened (%v), so it is sent whole.", len(message), err)
		return message
	}
	log.Printf("Your message is %d bytes, more than a quarter of the model's context window. The model gets its start and end; the full text is saved at %s for it to read.", len(message), path)

	return headAndTail(message, limit, func(head, tail int) string {
		lines := strings.Count(strings.TrimSuffix(message, "\n"), "\n") + 1
		return fmt.Sprintf("\n[... this message was %d bytes in %d lines, too large for the context window; this shows its first %d and last %d bytes. The full message is saved at %s: read it with read_file and start_line/end_line, or grep it with bash, to see the rest ...]\n", len(message), lines, head, tail, path)
	})
}

var fullMessageRe = regexp.MustCompile(`The full message is saved at (.+?): read it with`)

// FullUserMessage returns the full text of a message limitUserMessage cut, so
// /rewind can put it back in the prompt; any other message comes back as is.
func FullUserMessage(content string) string {
	m := fullMessageRe.FindStringSubmatch(content)
	if m == nil {
		return content
	}

	full, err := os.ReadFile(m[1])
	if err != nil {
		return content
	}

	return string(full)
}

// safeFileName keeps up to 64 letters, digits, '-' and '_', so a name cannot
// point outside the folder.
func safeFileName(name, fallback string) string {
	var b strings.Builder
	for _, r := range name {
		if b.Len() >= 64 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}

	if strings.Trim(b.String(), "_") == "" {
		return fallback
	}

	return b.String()
}

// ForgetSavedToolOutputFrom removes the output saved for message number and
// later, which a rewind to number takes back.
func ForgetSavedToolOutputFrom(uid string, number int) error {
	root := harnessPermissions.SavedToolOutputRoot()
	if root == "" {
		return nil
	}

	dir := filepath.Join(root, safeFileName(uid, "session"))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	var errs []error
	for _, entry := range entries {
		if n, ok := savedMessageNumber(entry.Name()); ok && n >= number {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				errs = append(errs, err)
			}
		}
	}

	return errors.Join(errs...)
}

// savedMessageNumber reads N from a file named mN-<name>-<random>.txt.
func savedMessageNumber(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, "m")
	if !ok {
		return 0, false
	}

	digits, _, found := strings.Cut(rest, "-")
	if !found {
		return 0, false
	}

	n, err := strconv.Atoi(digits)

	return n, err == nil && n >= 0
}

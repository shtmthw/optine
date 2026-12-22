package harnessPermissions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"github.com/shtmthw/optine/internal/approval"
)

// Answer is the user's response to an approval prompt.
type Answer int

const (
	No       Answer = iota // zero value: anything unclear is a no
	Once                   // this call only
	Remember               // this tool for the rest of the session
)

// AskFunc prompts the user to approve one tool call.
func AskFunc(tool string, reader *bufio.Reader, arguments map[string]any, content string) (Answer, error) {
	if err := logRequest(tool, arguments, content); err != nil {
		return No, err
	}

	// Notify the active interface that a prompt is up; the CLI ignores it.
	approval.Notify()

	if !approval.Attached() { // an interface shows its own buttons
		log.Print("Allow? [y] once  [a] always (this tool/command)  [N] no: ")
	}

	line, err := reader.ReadString('\n')
	if err != nil {
		return No, err
	}

	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return Once, nil

	case "a", "always":
		return Remember, nil

	default:
		return No, nil
	}
}

// logRequest shows what the agent wants to run, above the prompt line. It is
// one log line, so an interface shows it as one block.
func logRequest(tool string, arguments map[string]any, content string) error {
	encodedArgs, err := json.MarshalIndent(arguments, "  ", "  ")
	if err != nil {
		return fmt.Errorf("encoding tool arguments for approval: %w", err)
	}

	request := fmt.Sprintf("\nThe agent wants to run:\n  tool: %s\n  arguments: %s", tool, encodedArgs)
	if strings.TrimSpace(content) != "" {
		request += "\n  description: " + content
	}
	log.Print(request)

	return nil
}

// AskToolChoice prompts like AskFunc for a request of the agent, with
// choices as the buttons; see AskChoice.
func AskToolChoice(tool string, reader *bufio.Reader, arguments map[string]any, content string, choices []approval.Choice) (string, error) {
	if err := logRequest(tool, arguments, content); err != nil {
		return "", err
	}

	return AskChoice(reader, "", choices)
}

// AskChoice asks the user question with choices as the buttons, and returns
// the Key of the choice picked: typed as the key or as the label's word ("s"
// or "session" for "[s] session"). Anything else returns "", which callers
// must treat as the safe answer (no, skip, keep). An attached interface
// shows the question with the buttons; without one it is printed.
func AskChoice(reader *bufio.Reader, question string, choices []approval.Choice) (string, error) {
	approval.NotifyChoices(question, choices)

	if !approval.Attached() {
		labels := make([]string, len(choices))
		for i, c := range choices {
			labels[i] = c.Label
		}
		if question != "" {
			log.Print(question)
		}
		log.Print("Choose: " + strings.Join(labels, "  ") + ": ")
	}

	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}

	answer := strings.ToLower(strings.TrimSpace(line))
	for _, c := range choices {
		word := c.Label
		if _, after, ok := strings.Cut(c.Label, "] "); ok {
			word = after
		}
		if answer == strings.ToLower(c.Key) || answer == strings.ToLower(word) {
			return c.Key, nil
		}
	}

	return "", nil
}

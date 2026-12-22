package harnessPermissions

import (
	"bufio"
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/shtmthw/optine/internal/approval"
)

type quietListener struct{}

func (quietListener) ApprovalRequested() {}

// countingWriter counts log lines: each one is a block of its own in an
// interface.
type countingWriter struct {
	bytes.Buffer
	writes int
}

func (w *countingWriter) Write(b []byte) (int, error) {
	w.writes++
	return w.Buffer.Write(b)
}

// The request is one block with its arguments lined up. The typed choices
// are printed only without an interface, which shows buttons instead.
func TestAskFuncPrintsOneRequest(t *testing.T) {
	var out countingWriter
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&out)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
		approval.Set(nil)
	})

	ask := func() Answer {
		out.Reset()
		out.writes = 0
		answer, err := AskFunc("bash", bufio.NewReader(strings.NewReader("y\n")), map[string]any{"command": "ls"}, "why it asks")
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}

	want := "\nThe agent wants to run:\n  tool: bash\n  arguments: {\n    \"command\": \"ls\"\n  }\n  description: why it asks\n"

	approval.Set(quietListener{})
	if got := ask(); got != Once || out.String() != want || out.writes != 1 {
		t.Fatalf("answer %v, %d lines:\n%s", got, out.writes, out.String())
	}

	approval.Set(nil)
	if ask(); !strings.HasPrefix(out.String(), want+"Allow? [y] once") {
		t.Fatalf("without an interface the choices should be printed:\n%s", out.String())
	}
}

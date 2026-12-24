package harnessPermissions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Cancelling the parent context (a user interrupt) kills a running command
// promptly instead of waiting out its timeout, and says why in the output.
func TestExecBashContextInterruptKillsCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Interrupt once the command runs; bash itself can take a while to start.
	dir := t.TempDir()
	interrupted := make(chan time.Time, 1)
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(dir, "running")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		interrupted <- time.Now()
		cancel()
	}()

	text, code := ExecBashContext(ctx, "echo started; touch running; sleep 30", dir, time.Minute)
	elapsed := time.Since(<-interrupted)

	if elapsed > 10*time.Second {
		t.Fatalf("command ran %s after the interrupt", elapsed)
	}
	if code == 0 {
		t.Fatalf("killed command reported exit 0: %q", text)
	}
	if !strings.Contains(text, "started") {
		t.Fatalf("output before the interrupt lost: %q", text)
	}
	if !strings.Contains(text, "[interrupted by user, command killed]") {
		t.Fatalf("interrupt not reported: %q", text)
	}
	if strings.Contains(text, "timed out") {
		t.Fatalf("interrupt misreported as a timeout: %q", text)
	}
}

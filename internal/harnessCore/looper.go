package harnessCore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"

	"github.com/mattthew/optine/internal/dataTypes"
	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSandbox"
	"github.com/mattthew/optine/internal/harnessSession"
	"github.com/mattthew/optine/internal/harnessSnapshotter"
)

// ErrInterrupted is returned by AgentLoop when the user stopped the run.
var ErrInterrupted = fmt.Errorf("run interrupted by user: %w", context.Canceled)

// CompactFunc compacts the session mid-run and reports whether it compacted
// anything. It lives in the cli package, so the caller supplies it; nil turns
// mid-run compaction off.
type CompactFunc func() bool

// AgentLoop runs one user message against the session's history.
func AgentLoop(ctx context.Context, sess *harnessSession.Session, agentConfig dataTypes.AgentConfig, userMessage string, reader *bufio.Reader, compact CompactFunc) (string, error) {

	// kind agnostic.
	sess.Kind = harnessSession.KindFor(agentConfig.Provider, agentConfig.NativeToolCalling)
	sess.ToolCall = agentConfig.NativeToolCalling

	configDir := filepath.Dir(harnessPermissions.AuthPath)
	userMessageCount := sess.TotalUserMessages + 1

	// Fix the backend for this run. Resuming a session restores GitStatus from
	// disk and never re-detects git, so both captures must use the same choice.
	useGit := sess.GitStatus

	// In Secure Mode the agent never writes the workspace, so it is not
	// snapshotted per run; the staged changes are, for /rewind. A session in
	// Secure Mode never runs without its sandbox.
	if sess.Secure {
		sb := harnessSandbox.Active()
		if sb == nil || sb.Session != sess.UID {
			return "", errors.New("secure mode is on for this session but its sandbox is not running; nothing was run")
		}
		if err := sb.SnapshotStaged(userMessageCount); err != nil {
			log.Printf("Staged snapshot %s: %v", sess.UID, err)
			return "", err
		}
	}

	// takes a snapshot of the filesystem before running the userMessage thru the agent

	snapshotID := fmt.Sprintf("%s-before-%d", sess.UID, userMessageCount)
	switch {
	case sess.Secure:
	case useGit:
		if err := harnessSnapshotter.GitTrack(sess.Directory, filepath.Join(configDir, "gitBasedSnapshots"), snapshotID); err != nil {
			log.Printf("Git tracking %s: %v", sess.UID, err)
			return "", err
		}
	default:
		if err := harnessSnapshotter.Track(sess.Directory, filepath.Join(configDir, "nonGitBasedSnapshots"), snapshotID); err != nil {
			log.Printf("File tracking %s: %v", sess.UID, err)
			return "", err
		}
	}

	sess.BeginRun()

	// Rebuild the system message only when its inputs changed.
	if sess.SyncSystem() {
		log.Printf("session %s: system prompt changed — system prompt refreshed", sess.UID)
	}

	sess.AppendUser(limitUserMessage(sess, userMessage))

	var (
		result string
		err    error
	)

	switch agentConfig.NativeToolCalling {
	case true:
		result, err = NativeToolAgentCall(ctx, sess, reader, agentConfig.Provider, agentConfig.Model, compact)

	case false:
		result, err = nonNativeAgentCall(ctx, sess, reader, agentConfig.Provider, agentConfig.Model, compact)
	}

	interrupted := errors.Is(err, context.Canceled) || (err != nil && ctx.Err() != nil)
	if interrupted {
		// History already holds every completed turn (tool blocks are appended whole, with a result for every call).
		// Mark the cut so the model knows on the next message that this run did not finish.
		sess.AppendInterrupted()
	}

	commitErr := harnessSession.Commit(sess)
	if commitErr != nil {
		log.Printf("session %s: could not save history: %v", sess.UID, commitErr)
	} else if interrupted {
		log.Printf("session %s: interrupted run saved (%d messages)", sess.UID, sess.Len())
	}
	// takes another snapshot right after the agent is finished processing users request

	snapshotIDAfter := fmt.Sprintf("%s-after-%d", sess.UID, userMessageCount)

	switch {
	case sess.Secure:
	case useGit:
		if err := harnessSnapshotter.GitTrack(sess.Directory, filepath.Join(configDir, "gitBasedSnapshots"), snapshotIDAfter); err != nil {
			log.Printf("Git tracking %s: %v", sess.UID, err)
			return "", err
		}
	default:
		if err := harnessSnapshotter.Track(sess.Directory, filepath.Join(configDir, "nonGitBasedSnapshots"), snapshotIDAfter); err != nil {
			log.Printf("File tracking %s: %v", sess.UID, err)
			return "", err
		}
	}

	if interrupted {
		return "", ErrInterrupted
	}
	if err != nil {
		return "", err
	}
	return result, nil
}

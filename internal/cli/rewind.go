package cli

import (
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/mattthew/optine/internal/harnessCore"
	"github.com/mattthew/optine/internal/harnessSession"
	"github.com/mattthew/optine/internal/harnessSnapshotter"
	"github.com/mattthew/optine/internal/tui"
)

// /rewind takes the conversation back to before one of the user's messages,
// and with it everything that message and the later ones changed: the files
// their runs wrote, in Secure Mode the merges made since and the staged
// changes, and the saved session. All of it happens as soon as the message
// is picked.

// pickRewind opens the rewind picker. It is a variable so tests can drive
// /rewind without a live TUI.
var pickRewind = tui.PickRewind

// openRewind runs /rewind: the user picks a message and the rewind is
// applied at once. It returns the result that redraws the TUI: the
// conversation up to the picked message, a notice of what was put back, and
// that message's text in the input line. A failed rewind changes nothing in
// the history and redraws nothing.
func openRewind(sess *harnessSession.Session, configDir string) tui.AgentResult {
	turns := sess.UserTurns()
	if len(turns) == 0 {
		log.Println("No messages to rewind.")
		return tui.AgentResult{}
	}

	newestFirst := slices.Clone(turns)
	slices.Reverse(newestFirst)

	turn, ok := pickRewind(newestFirst)
	if !ok {
		return tui.AgentResult{}
	}

	dropped := droppedCompactions(sess, turn.Number)
	view := sess.TranscriptBefore(turn.Index)

	restored, kept, err := applyRewind(sess, configDir, turn.Number)
	if err != nil {
		log.Printf("Rewind to before message #%d failed, so the conversation was left as it was: %v", turn.Number, err)
		return tui.AgentResult{}
	}

	lines := []string{fmt.Sprintf("Rewound to before message #%d; its text is back in the prompt.", turn.Number)}
	if len(restored) > 0 {
		lines = append(lines, "Put back: "+strings.Join(restored, ", "))
	} else {
		lines = append(lines, "No files needed putting back.")
	}
	if sess.Secure {
		lines = append(lines, fmt.Sprintf("Staged changes are as they were when message #%d started; merges made since are undone.", turn.Number))
	}
	if len(kept) > 0 {
		lines = append(lines, "Kept your newer version of: "+strings.Join(kept, ", "))
	}
	if dropped != "" {
		lines = append(lines, "This goes back past "+dropped+".")
	}

	messages := tui.TranscriptMessages(view)
	messages = append(messages, tui.CommandMessage("/rewind", lines...))

	// A message stored cut down comes back in full.
	return tui.AgentResult{Messages: messages, Input: harnessCore.FullUserMessage(turn.Content)}
}

// droppedCompactions says which compactions a rewind to message number drops
// and what the model continues from instead, for the /rewind notice and log.
// It is empty when the rewind keeps them all.
func droppedCompactions(sess *harnessSession.Session, number int) string {
	kept := sess.CompactionsKept(number)
	dropped := sess.Compactions[kept:]
	if len(dropped) == 0 {
		return ""
	}

	past := fmt.Sprintf("compaction #%d, so its summary is", dropped[0].Number)
	if len(dropped) > 1 {
		past = fmt.Sprintf("compactions #%d-#%d, so their summaries are", dropped[0].Number, dropped[len(dropped)-1].Number)
	}

	then := "the model sees the earlier messages in full"
	if kept > 0 {
		then = fmt.Sprintf("the model continues from compaction #%d", sess.Compactions[kept-1].Number)
	}

	return fmt.Sprintf("%s dropped and %s", past, then)
}

// applyRewind rewinds to before message number and saves the shortened
// history, so the session file matches the restored files. The model's
// messages are cut from that history, so they follow by themselves. It
// returns the paths put back and, in Secure Mode, those kept because the
// user changed them after a merge.
func applyRewind(sess *harnessSession.Session, configDir string, number int) (restored, kept []string, err error) {
	messagesToRewind := len(sess.UserTurns()) - number + 1

	restored, kept, err = rewindMessages(messagesToRewind, sess, sess.Directory, configDir)
	if err != nil {
		return restored, kept, err
	}

	if err := harnessSession.Commit(sess); err != nil {
		log.Printf("session %s: could not save the rewound history: %v", sess.UID, err)
	}

	if err := harnessCore.ForgetSavedToolOutputFrom(sess.UID, number); err != nil {
		log.Printf("session %s: could not remove the saved tool output of the rewound messages: %v", sess.UID, err)
	}

	return restored, kept, nil
}

// rewindMessages removes the last messagesToRewind user messages, and
// everything that came after the first of them, from the history, and puts
// back the files their runs changed. Files go first: if restoring them fails,
// the history is still whole and the rewind can be tried again.
func rewindMessages(messagesToRewind int, s *harnessSession.Session, workdir, configDir string) (restored, kept []string, err error) {
	turns := s.UserTurns()
	if messagesToRewind <= 0 || messagesToRewind > len(turns) {
		return nil, nil, fmt.Errorf("cannot rewind %d of %d messages", messagesToRewind, len(turns))
	}

	cut := turns[len(turns)-messagesToRewind]

	// Secure Mode: merges made since go back out of the workspace and the
	// staged changes back to the start of that message. Casual runs before
	// Secure Mode was turned on are restored below as usual.
	if s.Secure {
		restored, kept, err = rewindStaged(s, cut.Number)
		if err != nil {
			return restored, kept, fmt.Errorf("rewinding the staged changes: %w", err)
		}
	}

	files, err := rewindFiles(s, workdir, configDir, cut.Number)
	restored = append(restored, files...)
	if err != nil {
		return restored, kept, err
	}
	slices.Sort(restored)
	restored = slices.Compact(restored)

	s.RewindTo(cut)

	return restored, kept, nil
}

// rewindFiles undoes the runs of message number from and later, newest first,
// then forgets their snapshots so the runs that reuse those numbers start
// clean. It returns the restored paths, sorted and without repeats.
func rewindFiles(s *harnessSession.Session, workdir, configDir string, from int) ([]string, error) {
	store := snapshotStore(s, configDir)

	var restored []string
	for _, pair := range harnessSnapshotter.CalculateSnapshotPairsFrom(store, s.UID, s.GitStatus, from) {
		if pair.Before == "" || pair.After == "" {
			log.Printf("Message #%d has no completed snapshot pair; its file changes cannot be restored.", pair.Count)
			continue
		}

		paths, err := restoreSnapshot(s.GitStatus, workdir, store, pair.Before, pair.After)
		restored = append(restored, paths...)
		if err != nil {
			return restored, fmt.Errorf("restoring the files of message #%d: %w", pair.Count, err)
		}
	}

	if err := harnessSnapshotter.ForgetSnapshotsFrom(store, s.UID, s.GitStatus, from); err != nil {
		return restored, fmt.Errorf("forgetting the rewound snapshots: %w", err)
	}

	slices.Sort(restored)

	return slices.Compact(restored), nil
}

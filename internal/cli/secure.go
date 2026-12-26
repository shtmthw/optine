package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"

	"github.com/shtmthw/optine/internal/approval"
	"github.com/shtmthw/optine/internal/harnessPermissions"
	"github.com/shtmthw/optine/internal/harnessProxy"
	"github.com/shtmthw/optine/internal/harnessSandbox"
	"github.com/shtmthw/optine/internal/harnessSession"
	"github.com/shtmthw/optine/internal/slashCommands"
	"github.com/shtmthw/optine/internal/tui"
)

// Secure Mode commands: /sandb turns it on, /review and /merge bring staged
// changes into the workspace after the user decided on each, /discard throws
// them away, and /revert, /redo and /rewind work on merges. Every decision
// is the user's; nothing is ever accepted by default.

// The interface hooks are variables so tests can drive the commands without
// a live TUI.
var (
	pickOption     = tui.PickOption
	notifyCommands = tui.NotifyCommands
	setSecure      = tui.SetSecure
	showReview     = tui.ShowReview
	updateReview   = tui.UpdateReview
	removeReview   = tui.RemoveReview

	// enableSandbox and setUpComputer are variables so tests can stand in for
	// a computer without the setup Windows needs.
	enableSandbox = harnessSandbox.Enable
	setUpComputer = harnessSandbox.Setup
)

// reviewRuns numbers the review screens, so the blocks of each one have
// keys of their own.
var reviewRuns int

// outcome is all a review leaves in the conversation: one small list with a
// row per decided item, updated in place as decisions and merges happen.
// The list of staged changes and the diffs are on screen only while they
// are being decided.
type outcome struct {
	key   string
	rows  []tui.ReviewRow
	index map[string]int // item title -> its row
	notes []string
}

func newOutcome() *outcome {
	reviewRuns++
	return &outcome{key: fmt.Sprintf("review-%d", reviewRuns), index: map[string]int{}}
}

// temp is the key of this review's blocks that go away once answered.
func (o *outcome) temp(name string) string { return o.key + "-" + name }

// set records what happened to the item titled title and redraws the list.
func (o *outcome) set(title, kind, text string) {
	row := tui.ReviewRow{Kind: kind, Text: text}
	if i, ok := o.index[title]; ok {
		o.rows[i] = row
	} else {
		o.index[title] = len(o.rows)
		o.rows = append(o.rows, row)
	}
	o.show()
}

// note replaces the one-line note under the list.
func (o *outcome) note(text string) {
	o.notes = []string{text}
	o.show()
}

func (o *outcome) show() {
	if len(o.rows)+len(o.notes) > 0 {
		updateReview(tui.ReviewBlock{Key: o.key, Rows: o.rows, Notes: o.notes})
	}
}

// tellModel adds a note for the model to the session and saves the session
// at once, so the note goes out with the next request even when optine is
// quit, or the session switched, before then. A session that never ran is
// not on disk yet; its first run saves the note with everything else.
func tellModel(sess *harnessSession.Session, note string) {
	sess.AppendNote(note)
	if err := harnessSession.Commit(sess); err != nil {
		log.Printf("session %s: could not save the note for the model: %v", sess.UID, err)
	}
}

// sessionCommands are the slash commands of sess's mode. /local sessions
// stay on local models, so they get a different /model and /resume than
// /remote ones; a resumed session keeps the mode it was saved with.
func sessionCommands(sess *harnessSession.Session) []slashCommands.Command {
	scope := slashCommands.RemoteSession
	if sess.LocalOnly {
		scope = slashCommands.LocalSession
	}

	return slashCommands.ForMode(scope, sess.Secure)
}

// activateSecure starts the sandbox of a session in Secure Mode, or makes
// sure none runs for a Casual one. It fails closed: a Secure session whose
// sandbox cannot be built must not run.
func activateSecure(sess *harnessSession.Session) error {
	if !sess.Secure {
		harnessSandbox.Deactivate()
		setSecure(-1)
		return nil
	}

	sb, err := harnessSandbox.Enable(sess.UID, sess.Directory)
	if err != nil {
		return err
	}
	setSecure(sb.Count())

	return nil
}

// runSandb turns Secure Mode on for sess. It stays on for the session.
func runSandb(sess *harnessSession.Session) {
	if sess.Secure {
		log.Println("Secure Mode is already on; it stays on for this session.")
		return
	}

	sb, err := enableSandbox(sess.UID, sess.Directory)
	if errors.Is(err, harnessSandbox.ErrNeedsSetup) && offerSetup() {
		sb, err = enableSandbox(sess.UID, sess.Directory)
	}
	if err != nil {
		log.Printf("Secure Mode was not turned on, and bash still runs as before: %v", err)
		return
	}

	sess.Secure = true
	sess.SecureFrom = sess.TotalUserMessages + 1
	tellModel(sess, "Secure Mode is now on. Your bash commands run in a sandbox: the workspace is read-only to them and every change you make (with bash, write_file or edit_file) is staged outside it, layered over the workspace so you see your own changes. The user reviews each staged change and decides whether it reaches their files. Home is not mounted. Network access goes only through an HTTP proxy that asks the user per domain; tools that ignore HTTP proxy settings (plain ssh, raw sockets, most database drivers) cannot connect."+sb.Notes())

	notifyCommands(sessionCommands(sess))
	setSecure(sb.Count())

	log.Printf("Secure Mode is on (%s). bash now runs in a sandbox: %s is read-only to it, its changes are staged for you to /review and /merge, home is not mounted, and its network goes only through optine's proxy, which asks you per domain. It stays on for this session.", sb.Version, sb.Root)
}

// offerSetup asks whether to prepare this computer for Secure Mode, which
// Windows needs once, and does it. It reports whether that worked.
func offerSetup() bool {
	log.Println("Secure Mode needs a one-time setup on Windows: a local account without rights that bash will run as, firewall rules that let it reach only optine's proxy, and a folder for it in ProgramData. Windows will ask for administrator rights. `optine sandbox-remove` takes all of it away again.")
	picked, ok := pickOption("Set up Secure Mode on this computer? (↑/↓, Enter, Esc):", []tui.EffortChoice{
		{Level: "no", Label: "Not now"},
		{Level: "yes", Label: "Set it up (asks for administrator rights)"},
	})
	if !ok || picked != "yes" {
		return false
	}
	if err := setUpComputer(); err != nil {
		log.Printf("The setup did not finish: %v", err)
		return false
	}
	log.Println("The setup is done.")

	return true
}

// activeSandbox is sess's running sandbox, or nil with a message.
func activeSandbox(sess *harnessSession.Session, command string) *harnessSandbox.Sandbox {
	if !sess.Secure {
		log.Printf("%s works in Secure Mode only; /sandb turns it on.", command)
		return nil
	}
	sb := harnessSandbox.Active()
	if sb == nil || sb.Session != sess.UID {
		log.Printf("%s: the Secure Mode sandbox of this session is not running.", command)
		return nil
	}

	return sb
}

// The items /review accepted that /merge has not written yet, by title. A
// rejection is not kept: it drops the change from staging at once.
var (
	reviewSession  string
	reviewAccepted = map[string]harnessSandbox.Item{}
)

func clearDecisions() {
	reviewSession = ""
	reviewAccepted = map[string]harnessSandbox.Item{}
	showPending()
}

// pendingKey is the one block that lists the accepted changes waiting for
// /merge. Every change to them redraws it at the bottom, so however many
// reviews run, it is on screen once.
const pendingKey = "review-pending"

// showPending redraws the waiting accepted changes, or takes the block away
// when there are none.
func showPending() {
	removeReview(pendingKey)
	if len(reviewAccepted) == 0 {
		return
	}

	b := tui.ReviewBlock{Key: pendingKey, Notes: []string{"waiting for /merge, which writes them into your workspace"}}
	for _, it := range acceptedItems() {
		b.Rows = append(b.Rows, tui.ReviewRow{Kind: "accepted", Text: it.Title})
	}
	showReview(b)
}

// waitingNote marks an item already accepted in an earlier review.
const waitingNote = "accepted, waiting for /merge"

// acceptedItems lists the accepted items in title order.
func acceptedItems() []harnessSandbox.Item {
	titles := make([]string, 0, len(reviewAccepted))
	for t := range reviewAccepted {
		titles = append(titles, t)
	}
	sort.Strings(titles)

	items := make([]harnessSandbox.Item, len(titles))
	for i, t := range titles {
		items[i] = reviewAccepted[t]
	}

	return items
}

var (
	itemChoices = []approval.Choice{
		{Key: "y", Label: "[y] accept"},
		{Key: "r", Label: "[r] reject"},
		{Key: "s", Label: "[s] skip, decide later"},
	}
	groupChoices = append(append([]approval.Choice{}, itemChoices...), approval.Choice{Key: "d", Label: "[d] show every diff"})
)

// runReview lists every staged change against the current workspace and
// asks for a decision on each. It never merges: accepted changes wait for
// /merge.
func runReview(ctx context.Context, sess *harnessSession.Session, r *bufio.Reader) {
	sb := activeSandbox(sess, "/review")
	if sb == nil {
		return
	}
	if reviewSession != sess.UID {
		clearDecisions()
	}

	items, unchanged, err := sb.Review()
	if err != nil {
		log.Printf("/review: reading the staged changes failed: %v", err)
		return
	}
	setSecure(sb.Count())

	// An accepted change that is no longer staged has nothing left to merge.
	staged := map[string]bool{}
	for _, it := range items {
		staged[it.Title] = true
	}
	for title := range reviewAccepted {
		if !staged[title] {
			delete(reviewAccepted, title)
		}
	}
	showPending()

	if len(items) == 0 {
		log.Println("Nothing is staged.")
		return
	}

	// The list stays up while the review runs; afterwards only the outcome
	// is left.
	out := newOutcome()
	list := summaryBlock(items, unchanged)
	list.Key = out.temp("list")
	showReview(list)
	defer removeReview(list.Key)

	var plain, rest []harnessSandbox.Item
	for _, it := range items {
		if len(it.Changes) == 1 && it.Risky() == "" && it.Changes[0].Bulk == "" {
			plain = append(plain, it)
		} else {
			rest = append(rest, it)
		}
	}

	decide := items
	if len(plain) > 1 {
		key, err := harnessPermissions.AskChoice(r,
			fmt.Sprintf("Decide each change, or accept the %d plain source files (not risky, not bulk) and decide the rest one by one?", len(plain)),
			[]approval.Choice{{Key: "e", Label: "[e] decide each"}, {Key: "b", Label: fmt.Sprintf("[b] accept the %d plain files", len(plain))}, {Key: "c", Label: "[c] cancel"}})
		switch {
		case err != nil || key == "" || key == "c":
			log.Println("Review cancelled; nothing was decided.")
			return
		case key == "b":
			for _, it := range plain {
				reviewAccepted[it.Title] = it
			}
			showPending()
			decide = rest
		}
	}

	reviewSession = sess.UID
	decideItems(ctx, sess, sb, r, decide, out)
	showPending() // what still waits for /merge stays last
}

// decideItems shows each item and takes the user's decision: an accepted
// item waits for the merge, a rejected one is dropped from staging right
// away and the model is told. Once decided, the item's diff goes and its
// row in out says what happened. It returns false when the run was
// interrupted.
func decideItems(ctx context.Context, sess *harnessSession.Session, sb *harnessSandbox.Sandbox, r *bufio.Reader, items []harnessSandbox.Item, out *outcome) bool {
	itemKey := out.temp("item")
	defer removeReview(itemKey)

	var rejected []string
	defer func() {
		if len(rejected) > 0 {
			tellModel(sess, "Secure Mode review: the user rejected your staged changes to "+strings.Join(rejected, ", ")+"; they were dropped from staging and the user's files are unchanged. Do not make these changes again unless the user asks.")
		}
	}()

	for i, it := range items {
		if ctx.Err() != nil {
			log.Println("Review interrupted; the decisions made so far are kept.")
			return false
		}

		for j, b := range itemBlocks(sb, it, false, i+1, len(items)) {
			b.Key = itemKey
			if _, ok := reviewAccepted[it.Title]; ok && j == 0 {
				b.Meta += " · " + waitingNote
			}
			showReview(b)
		}
		choices := itemChoices
		if len(it.Changes) > 1 {
			choices = groupChoices
		}

		for {
			key, err := harnessPermissions.AskChoice(r, "Accept or reject "+it.Title+"?", choices)
			if err != nil {
				return false
			}
			if key == "d" {
				for _, b := range itemBlocks(sb, it, true, i+1, len(items)) {
					b.Key = itemKey
					showReview(b)
				}
				continue
			}

			removeReview(itemKey)
			switch key {
			case "y":
				reviewAccepted[it.Title] = it // this version, as just shown
				showPending()
			case "r":
				if err := sb.Reject([]harnessSandbox.Item{it}); err != nil {
					out.set(it.Title, "failed", it.Title+"  not rejected: "+err.Error())
					break
				}
				rejected = append(rejected, it.Paths()...)
				setSecure(sb.Count())
				out.set(it.Title, "rejected", it.Title)
				delete(reviewAccepted, it.Title)
				showPending() // what still waits stays last
			default:
				// A skip, or an answer that is not a decision, changes
				// nothing: an earlier accept stands.
			}
			break
		}
	}

	return true
}

// confirmMerge asks before the accepted changes are written into the
// workspace.
func confirmMerge(r *bufio.Reader, accepted int) bool {
	key, err := harnessPermissions.AskChoice(r,
		fmt.Sprintf("Write the %d accepted change(s) into your workspace now? They replace the current versions there (the red lines are what gets replaced).", accepted),
		[]approval.Choice{{Key: "m", Label: "[m] merge now"}, {Key: "l", Label: "[l] later"}})

	return err == nil && key == "m"
}

// runMerge writes the accepted changes into the workspace after the user
// confirms. With none accepted yet it reviews first. It is the only command
// that merges.
func runMerge(ctx context.Context, sess *harnessSession.Session, r *bufio.Reader) {
	sb := activeSandbox(sess, "/merge")
	if sb == nil {
		return
	}
	if reviewSession != sess.UID {
		clearDecisions()
	}

	if len(reviewAccepted) == 0 {
		runReview(ctx, sess, r)
		if len(reviewAccepted) == 0 || ctx.Err() != nil {
			return
		}
	}

	if confirmMerge(r, len(reviewAccepted)) {
		applyDecisions(ctx, sess, sb, r, newOutcome())
	}
}

// applyDecisions merges, then asks again about items that changed since the
// review, until none is left or the user decides nothing more.
func applyDecisions(ctx context.Context, sess *harnessSession.Session, sb *harnessSandbox.Sandbox, r *bufio.Reader, out *outcome) {
	for {
		accepted := acceptedItems()
		clearDecisions()

		res, err := sb.Merge(accepted, sess.TotalUserMessages)
		reportMerge(sess, res, out)
		setSecure(sb.Count())
		if err != nil {
			log.Printf("/merge: %v", err)
			return
		}
		if len(res.Stale) == 0 {
			return
		}

		fresh, _, err := sb.Review()
		if err != nil {
			log.Printf("/merge: %v", err)
			return
		}
		var again []harnessSandbox.Item
		for _, it := range fresh {
			if sharesPath(it, res.Stale) {
				again = append(again, it)
			}
		}
		reviewSession = sess.UID
		if !decideItems(ctx, sess, sb, r, again, out) {
			return
		}
		if len(reviewAccepted) == 0 || !confirmMerge(r, len(reviewAccepted)) {
			return
		}
	}
}

// reportMerge records what a merge did in out and tells the model.
func reportMerge(sess *harnessSession.Session, res harnessSandbox.MergeResult, out *outcome) {
	var merged, failed []string
	for _, it := range res.Merged {
		merged = append(merged, it.Paths()...)
		out.set(it.Title, "merged", it.Title)
	}
	for _, it := range res.Stale {
		out.set(it.Title, "stale", it.Title+"  changed since you reviewed it, asking again")
	}
	titles := make([]string, 0, len(res.Failed))
	for title := range res.Failed {
		titles = append(titles, title)
	}
	sort.Strings(titles)
	for _, title := range titles {
		failed = append(failed, title+": "+res.Failed[title])
		out.set(title, "failed", title+"  "+res.Failed[title]+" (still staged)")
	}
	if res.Number > 0 {
		out.note(fmt.Sprintf("merge #%d · /revert undoes it", res.Number))
	}

	var note []string
	if len(merged) > 0 {
		note = append(note, "merged into the user's files: "+strings.Join(merged, ", "))
	}
	if len(failed) > 0 {
		note = append(note, "could not be merged and are still staged: "+strings.Join(failed, "; "))
	}
	if len(note) > 0 {
		tellModel(sess, "Secure Mode review of your staged changes. "+strings.Join(note, ". ")+".")
	}
}

// runDiscard throws every staged change away after the user confirms.
func runDiscard(sess *harnessSession.Session, r *bufio.Reader) {
	sb := activeSandbox(sess, "/discard")
	if sb == nil {
		return
	}

	items, _, err := sb.Review()
	if err != nil {
		log.Printf("/discard: %v", err)
		return
	}
	if len(items) == 0 {
		log.Println("Nothing is staged.")
		return
	}

	out := newOutcome()
	list := summaryBlock(items, 0)
	list.Key = out.temp("list")
	showReview(list)
	key, err := harnessPermissions.AskChoice(r,
		fmt.Sprintf("Throw away all %d staged change(s) listed above? This cannot be undone.", len(items)),
		[]approval.Choice{{Key: "d", Label: "[d] discard all"}, {Key: "c", Label: "[c] cancel"}})
	removeReview(list.Key)
	if err != nil || key != "d" {
		out.note("nothing was discarded")
		return
	}

	paths, err := sb.Discard()
	setSecure(sb.Count())
	if err != nil {
		log.Printf("/discard: %v", err)
		return
	}
	clearDecisions()

	for i, p := range paths {
		if i == groupListMax {
			break
		}
		out.rows = append(out.rows, tui.ReviewRow{Kind: "discarded", Text: p})
	}
	more := ""
	if len(paths) > groupListMax {
		more = fmt.Sprintf(", %d not listed", len(paths)-groupListMax)
	}
	out.note(fmt.Sprintf("discarded %d staged change(s)%s", len(paths), more))
	tellModel(sess, "The user discarded all of your staged changes (do not make them again unless the user asks): "+strings.Join(paths, ", ")+".")
}

// secureRestore runs /revert (undo the latest merge, its changes back to
// staging) and /redo (apply it again) in Secure Mode.
func secureRestore(sess *harnessSession.Session, r *bufio.Reader, redo bool) {
	verb := "/revert"
	if redo {
		verb = "/redo"
	}
	sb := activeSandbox(sess, verb)
	if sb == nil {
		return
	}

	undo := sb.Revert
	if redo {
		undo = sb.Redo
	}
	n, restored, kept, err := undo(askConflict(r))
	setSecure(sb.Count())
	clearDecisions() // staging changed under them

	if len(restored)+len(kept) > 0 {
		block := tui.ReviewBlock{Notes: []string{fmt.Sprintf("merge #%d undone · its changes are staged again for /review", n)}}
		if redo {
			block.Notes = []string{fmt.Sprintf("merge #%d applied again", n)}
		}
		for _, p := range restored {
			block.Rows = append(block.Rows, tui.ReviewRow{Kind: "restored", Text: p})
		}
		for _, p := range kept {
			block.Rows = append(block.Rows, tui.ReviewRow{Kind: "kept", Text: p + "  you changed it after the merge"})
		}
		showReview(block)
	}
	if len(restored) > 0 {
		if redo {
			tellModel(sess, fmt.Sprintf("The user applied merge #%d again; these files are in their workspace now: %s.", n, strings.Join(restored, ", ")))
		} else {
			tellModel(sess, fmt.Sprintf("The user undid merge #%d; these files are back as they were, and your versions are staged again awaiting review: %s.", n, strings.Join(restored, ", ")))
		}
	}
	if err != nil {
		log.Printf("%s: %v", verb, err)
	} else if len(restored)+len(kept) == 0 {
		log.Printf("%s: nothing needed changing.", verb)
	}
}

// promptReader answers the conflict prompts of a Secure Mode /rewind: the
// reader of the agent call that runs the command. RunAgentSession sets it.
var promptReader *bufio.Reader

// rewindStaged is the Secure Mode part of a rewind to message m: merges made
// from then on are undone and staging goes back to the start of message m,
// so what the agent staged in the rewound messages is gone. It returns the
// workspace paths put back and those kept because the user changed them
// after a merge.
func rewindStaged(s *harnessSession.Session, m int) (restored, kept []string, err error) {
	sb := harnessSandbox.Active()
	if sb == nil || sb.Session != s.UID {
		return nil, nil, errors.New("the Secure Mode sandbox of this session is not running")
	}

	restored, kept, err = sb.Rewind(m, s.SecureFrom, askConflict(promptReader))
	clearDecisions() // staging changed under them
	setSecure(sb.Count())
	if err != nil {
		return restored, kept, err
	}
	if m < s.SecureFrom {
		s.SecureFrom = m // the next run is message m, in Secure Mode
	}

	return restored, kept, nil
}

// askConflict asks before an undo replaces a file the user changed after the
// merge. Without a reader the user's file is kept.
func askConflict(r *bufio.Reader) harnessSandbox.Conflict {
	return func(path string, notes, diff []string) bool {
		if r == nil {
			return false
		}
		reviewRuns++
		key := fmt.Sprintf("conflict-%d", reviewRuns)
		defer removeReview(key)
		showReview(tui.ReviewBlock{
			Key:   key,
			Title: path, Meta: "you changed it after it was merged",
			Risk:  "undoing the merge replaces your version with the one from before the merge",
			Notes: notes, Diff: diff, Right: "WHAT THE UNDO PUTS BACK",
		})
		key, err := harnessPermissions.AskChoice(r, "Replace your version of "+path+"?",
			[]approval.Choice{{Key: "o", Label: "[o] overwrite with the earlier version"}, {Key: "k", Label: "[k] keep mine"}})

		return err == nil && key == "o"
	}
}

// runNetwork lets Casual Mode stop asking about each domain.
func runNetwork(sess *harnessSession.Session) {
	if sess.Secure {
		log.Println("Secure Mode asks about every new domain; allowing all of them is for Casual Mode only.")
		return
	}

	all := harnessProxy.AllowAll()
	picked, ok := pickOption("Network access for bash in Casual Mode (↑/↓, Enter, Esc):", []tui.EffortChoice{
		{Level: "ask", Label: "Ask about each new domain", Current: !all},
		{Level: "all", Label: "Allow every domain until optine exits (no prompts)", Current: all},
	})
	if !ok {
		return
	}

	harnessProxy.SetAllowAll(picked == "all")
	if auditPath, err := harnessPermissions.DefaultAuditPath(); err == nil {
		_ = harnessPermissions.WriteAudit(auditPath, harnessPermissions.AuditRecord{
			Command: "network allow-all " + picked, Dir: sess.Directory, Decision: picked, By: "user", Reason: "/network in Casual Mode",
		})
	}

	if picked == "all" {
		log.Println("bash may now reach every domain without asking, until optine exits. The denylist still applies. In Casual Mode the proxy only sees tools that honour proxy settings.")
	} else {
		log.Println("bash asks about each new domain again.")
	}
}

func sharesPath(it harnessSandbox.Item, others []harnessSandbox.Item) bool {
	for _, o := range others {
		for _, p := range o.Paths() {
			for _, q := range it.Paths() {
				if p == q {
					return true
				}
			}
		}
	}

	return false
}

// summaryBlock lists the items, risky ones marked.
func summaryBlock(items []harnessSandbox.Item, unchanged int) tui.ReviewBlock {
	b := tui.ReviewBlock{
		Rule:  true,
		Title: "Secure Mode review",
		Meta:  fmt.Sprintf("%d staged change(s) · compared with your files as they are now", len(items)),
	}
	for i, it := range items {
		kind := "group"
		if len(it.Changes) == 1 {
			kind = it.Changes[0].Kind
		}
		text := fmt.Sprintf("%2d  %s", i+1, it.Title)
		if _, ok := reviewAccepted[it.Title]; ok {
			text += "  · " + waitingNote
		}
		b.Rows = append(b.Rows, tui.ReviewRow{Kind: kind, Text: text, Risk: it.Risky()})
	}
	if unchanged > 0 {
		b.Notes = append(b.Notes, fmt.Sprintf("%d staged file(s) match your files exactly; the next merge drops them", unchanged))
	}

	return b
}

const (
	groupListMax  = 200 // entries a group lists (the TUI folds lists to 8 rows)
	groupDiffsMax = 200 // diffs [d] shows
)

// itemBlocks shows one item: its diff, or for a group its entries (every
// diff with details).
func itemBlocks(sb *harnessSandbox.Sandbox, it harnessSandbox.Item, details bool, n, total int) []tui.ReviewBlock {
	if len(it.Changes) == 1 {
		c := it.Changes[0]
		notes, diff := sb.Show(c)
		return []tui.ReviewBlock{{
			Title: c.Path, Meta: fmt.Sprintf("%d of %d · %s", n, total, c.Kind),
			Risk: c.Risk, Notes: notes, Diff: diff,
		}}
	}

	head := tui.ReviewBlock{Title: it.Title, Meta: fmt.Sprintf("%d of %d · one decision for all %d entries", n, total, len(it.Changes)), Risk: it.Risky()}
	if !details {
		for i, c := range it.Changes {
			if i == groupListMax {
				head.Notes = append(head.Notes, fmt.Sprintf("and %d more; [d] shows every diff", len(it.Changes)-groupListMax))
				break
			}
			head.Rows = append(head.Rows, tui.ReviewRow{Kind: c.Kind, Text: c.Path, Risk: c.Risk})
		}
		return []tui.ReviewBlock{head}
	}

	blocks := []tui.ReviewBlock{head}
	for i, c := range it.Changes {
		if i == groupDiffsMax {
			blocks = append(blocks, tui.ReviewBlock{Notes: []string{fmt.Sprintf("%d more not shown", len(it.Changes)-groupDiffsMax)}})
			break
		}
		notes, diff := sb.Show(c)
		blocks = append(blocks, tui.ReviewBlock{Title: c.Path, Meta: c.Kind, Risk: c.Risk, Notes: notes, Diff: diff})
	}

	return blocks
}

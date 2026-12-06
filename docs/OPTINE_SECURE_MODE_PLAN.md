OPTINE SECURE MODE: SANDBOXED BASH WITH STAGED CHANGES AND HUMAN REVIEW
Implementation plan for the coding agent. Read all of it before writing any code.


=====================================================================
0. READ THIS FIRST: THE CODEBASE ALREADY HAS PARTS OF THIS
=====================================================================

Optine is a working Go project with heavy test coverage. Several pieces this
plan needs may already exist, fully or partly. Before writing anything:

1. Explore the repo and find what exists. At minimum, read:
   - internal/harnessPermissions/bashPolicy.go
       ExecBash / ExecBashContext (the single place bash is executed),
       CleanEnv, WriteAudit / DefaultAuditPath (JSONL audit log),
       BashPolicy, InsideRoot, IsSensitive, grants.
   - internal/harnessPermissions/commandClassifier.go (mvdan/sh classifier)
   - internal/harnessPermissions/optineConfigDir.go (config dir location)
   - internal/harnessPermissions/approvedDirs.go, askApproval.go,
     readFilePolicy.go, writePolicy.go, editPolicy.go
   - internal/approval/ (approval prompts)
   - internal/harnessTools/ (bash.go, readFile.go, write.go, edit.go)
   - internal/harnessSnapshotter/ (git and content-addressed snapshots,
     writeAtomic, Track, Revert)
   - internal/harnessSession/ (session storage, rewind)
   - internal/tui/editView.go (side-by-side diff view), toolView.go
   - internal/slashCommands/ and internal/cli/ (command registration)
2. Search for anything already named sandbox, secure, proxy, overlay, bwrap,
   staging, review or merge. Reuse it. Do not build a second copy.
3. Before coding, write a short report: what already exists, what you will
   reuse, what is missing, and which files you plan to touch. Wait for my
   approval of that report.
4. If something in this plan conflicts with how the code already works,
   stop and ask. Do not silently redesign existing behaviour.


=====================================================================
1. CODING RULES (MY PREFERENCES)
=====================================================================

- Idiomatic, simple Go. Clean naming. Few types. Prefer plain functions over
  methods.
- Minimal changes to existing code. Do not refactor unrelated code.
- Keep the existing package layout. New code goes in new packages only if no
  existing package fits (suggested: internal/harnessSandbox and
  internal/harnessProxy).
- Do not merge the separate provider tool loops.
- Every phase must compile, pass all existing tests and add its own tests.
- Never weaken an existing permission check to make something work.
- If unsure, ask instead of guessing.


=====================================================================
2. THE DESIGN IN ONE PARAGRAPH
=====================================================================

In Secure Mode that is triggered by a command /sandb (do not implement it in this job, just write the wiring for it.), the agent never writes to the user's real workspace. Its
bash runs in an OS sandbox where the real workspace (call it A) is
read-only. Every change the agent makes (new file, edit, delete) lands in a
separate staging directory (call it B) that lives OUTSIDE the workspace. The
agent sees A with its own changes layered on top. B keeps accumulating
across any number of agent runs. There is no snapshot per run and no
three-way merge. When the user is ready, they review every staged file as a
diff against the CURRENT A, explicitly accept or reject each one, and only
accepted files are written into A. Nothing is ever auto-accepted.

Core principle: nothing leaves the sandbox without an explicit human
decision, made with full visibility.


=====================================================================
3. HARD REQUIREMENTS (NON-NEGOTIABLE)
=====================================================================

R1. FAIL CLOSED. If the sandbox cannot be set up (bwrap missing,
    unprivileged user namespaces disabled, overlay unsupported, unsupported
    OS), Secure Mode refuses to start and says exactly why. It must never
    fall back to running bash unsandboxed.
R2. The real workspace A is never written by the agent. Only the merge step
    writes to A upon calling /merge and being abel to visually see the changed files, their diffs in the TUI ( dont implement in this job either, just prepare the wiring for it.), and only for files the user accepted.
R3. No auto-accept, for anything, including gitignored, generated or
    dependency directories (node_modules is where malicious code hides).
R4. Review diffs are always against the CURRENT contents of A, so the user
    sees any of their own edits that a merge would overwrite.
R5. The staging dir B, the domain allowlist and all Optine config live
    outside the workspace, where sandboxed bash cannot write.
R6. The user's home directory is not mounted in the sandbox (except
    explicitly allowed read-only paths, see 4.4).
R7. All network access from sandboxed bash goes through Optine's proxy. No
    direct route out.
R8. Every network decision and every merge decision is written to the
    existing JSONL audit log.
R9. The dedicated read_file / write_file / edit_file tools must follow the
    same rules as bash in Secure Mode (see 4.6). Otherwise they are a hole
    around the sandbox.


=====================================================================
4. COMPONENTS
=====================================================================

4.1 Platform check (startup)
- Linux only for now. On macOS or anything else, Secure Mode is unavailable
  (fail closed with a clear message). Casual Mode keeps working everywhere.
- Check, and report each failure clearly:
  - bubblewrap installed (prefer system bwrap); record `bwrap --version`.
  - unprivileged user namespaces allowed. Note: Ubuntu 24.04+ may block them
    through AppArmor (kernel.apparmor_restrict_unprivileged_userns).
  - overlayfs usable inside a user namespace (kernel 5.11+).
- Do a real test launch (for example `bwrap ... true` with the overlay)
  rather than trusting version numbers.

4.2 Staging dir layout
- Per session, under Optine's config or cache dir (find the existing
  location in optineConfigDir.go and harnessSession), for example:
      <optine-dir>/sandboxes/<session-id>/upper   (this is B)
      <optine-dir>/sandboxes/<session-id>/work   (this is A)
- upper and work must be on the same filesystem as each other.
- B must not be inside the workspace. overlayfs refuses overlapping layers,
  and tools like git and grep would trip over it.

4.3 Overlay mount (how the agent sees A plus its own changes)
- lowerdir = the real workspace A (read-only)
- upperdir = B
- result mounted at the workspace path inside the sandbox
- Mount the overlay per bash command, inside that command's bwrap
  invocation. Each command is its own sandbox, and B persists between
  commands. This keeps the window where A is mounted as a lower layer as
  short as possible (editing a mounted lower layer is undefined behaviour in
  overlayfs; between commands the user may edit A freely).
- Serialize bash commands in Secure Mode (one at a time). Two overlay mounts
  must never share the same upper dir at once.
- Mount with redirect_dir=off (and keep metacopy off), so directory renames
  become plain copies that the review can show.
- Use bwrap's overlay options if the installed bwrap supports them (check
  `bwrap --help`), otherwise mount the overlay yourself inside the new user
  namespace. Pick one approach and keep it in one place.

4.4 Sandbox profile (bwrap)
- New namespaces: user, pid, ipc, net (--unshare-net), uts.
- --die-with-parent, --new-session.
- Fresh /proc (--proc /proc), minimal /dev (--dev /dev), private tmpfs /tmp.
- Read-only system dirs needed to run tools: /usr, /bin, /lib, /lib64 (if
  present), /etc entries needed by tools, CA certificates (/etc/ssl,
  /etc/ca-certificates) so HTTPS through the proxy still verifies.
- Home NOT mounted. Toolchains that live in home (~/go, ~/.cargo, ~/.nvm,
  ~/.local/bin, ~/.rustup and so on) will break builds. Provide a
  user-configurable list of extra READ-ONLY paths, and ask me what the
  default list should be.
- Tool caches (GOCACHE, GOMODCACHE, npm cache, pip cache, cargo registry)
  must be writable but must not write into home. Point them via environment
  variables at a per-session sandbox cache dir outside the workspace.
- Use the existing CleanEnv as the base environment, then add the proxy
  variables (4.5) and the cache variables.
- Never bind-mount: the Optine config dir, the staging dir itself as a
  writable path other than through the overlay, ~/.ssh, ~/.aws, ~/.config,
  browser profiles, or anything with credentials.
- Later hardening (not now, note it in a TODO): seccomp filter blocking
  ptrace, process_vm_readv/writev, io_uring, and non-AF_UNIX sockets.
- Keep the existing timeout and process-group kill behaviour from
  ExecBashContext. Note: with --unshare-pid and --die-with-parent, the
  existing comment about escaped background processes is finally fixed.

4.5 Network proxy (both modes)
- One proxy, implemented in Optine (Go), running outside the sandbox.
- Support HTTP (absolute-URI requests) and HTTPS via CONNECT. SOCKS5 is
  optional, later.
- Decision per request is by hostname (and port):
  - on the allowlist: allow
  - on the denylist: refuse
  - unknown: ask the user once, through the existing approval UI, with
    answers Once / Session / Always (match the existing Ask() answer style)
- Resolve DNS only after a request is allowed. The sandbox has no resolver
  of its own, so DNS cannot be used to leak data.
- Exact host matching by default. Wildcards only if the user explicitly
  adds one.
- "Always" entries are saved per workspace in Optine's config dir (outside
  the workspace, so bash cannot edit them).
- Log every decision to the JSONL audit log.
- Getting traffic out of the sandbox (Secure Mode): the sandbox has
  --unshare-net, so there is no network at all. Bind-mount a unix socket
  from the proxy into the sandbox, and run a tiny relay inside the sandbox
  that listens on 127.0.0.1:<port> and forwards to that socket. Suggested:
  the Optine binary itself, bind-mounted read-only and run as
  `optine __relay` (an internal subcommand), so no socat dependency. Then
  set HTTP_PROXY / HTTPS_PROXY / ALL_PROXY (and lowercase versions) to
  http://127.0.0.1:<port>.
- Casual Mode: no sandbox, so just set the same proxy env vars on bash
  through CleanEnv. This is cooperative: tools that ignore proxy variables
  can bypass it. The UI and docs must say so honestly. In Secure Mode the
  proxy is enforced.
- Tools that do not use HTTP proxies (plain ssh, raw sockets, UDP, most
  database drivers) will fail in Secure Mode. That is correct (fail closed).

4.6 read_file / write_file / edit_file in Secure Mode
- read_file: read from B if the path exists there (and is not a whiteout),
  otherwise from A. A whiteout in B means the file is deleted, so report
  "not found".
- write_file and edit_file: write into B, never into A. For edits, if the
  file is not in B yet, copy it from A into B first (same as overlay
  copy-up), preserving mode, then edit the copy.
- Deleting through these tools (if supported) must create a proper overlay
  whiteout in B (character device 0/0), or go through bash. Check how the
  kernel expects whiteouts and match it exactly.
- Reuse the existing tools, approved-dir checks and atomic-write helpers.
  Add a Secure Mode branch rather than duplicating the tools.

4.7 Reading the staged changes (B)
- Walk B and classify every entry:
  - regular file: added (not in A) or modified (exists in A)
  - whiteout (char device 0:0): deleted
  - opaque directory (trusted.overlay.opaque or
    user.overlay.opaque xattr, depending on how it was mounted): the
    directory was replaced; treat every A entry under it as deleted unless B
    has it
  - mode-only change: show it as a change
  - symlink: show the link target. Never follow links when reading or
    merging. Flag any symlink pointing outside the workspace.
- Check which xattr namespace (trusted.* or user.*) whiteouts and opaque
  markers use for an unprivileged overlay, and handle that.

4.8 Review
- A review screen (reuse internal/tui/editView.go side-by-side diffs if
  possible) listing every staged change.
- Each diff is B's version against the CURRENT file in A, read at review
  time (requirement R4). If the user changed A after the agent's copy, their
  newer lines show up as being removed, so they can see what would be lost.
- Ordering: source files first, generated or bulk paths after.
- Group bulk paths (gitignored dirs, node_modules, build output, caches) into
  one line item each, for example "node_modules/: 4,312 files". The group
  still requires an explicit accept or reject. It can be expanded for
  details.
- Flag risky files loudly:
  .git/hooks/*, .git/config, Makefile, package.json (scripts),
  .github/workflows/*, CI configs, .envrc, shell startup files, any file
  whose executable bit changed, symlinks out of the workspace.
- Per item: Accept or Reject. Bulk "accept all shown source files" is
  allowed, but only as an explicit user action, never a default.
- Show a clear warning before merging: accepted files overwrite the current
  versions in A.

4.9 Merge (applying accepted changes to A)
- In Secure Mode, do NOT take per-run snapshots of A (the agent never writes A).
  Snapshot A only around merges: one snapshot before and one after each merge,
  covering only the files that merge writes or deletes. The "after" snapshot
  is used to detect user edits made after the merge when undoing it.
- Before writing anything, take a snapshot of A with the existing
  snapshotter (git or content-addressed backend), so the whole merge can be
  undone with the existing revert flow.
- At review time, record a hash of each A file as it was displayed. At
  apply time, re-hash it. If it changed in between, do not write; show that
  item again for a fresh decision.
- Writes: temp file + rename (reuse writeAtomic), preserving mode. Create
  parent dirs as needed. Deletions remove the file in A.
- After applying, remove the accepted entries from B. Rejected entries are
  also removed from B (rejecting means discarding).
- Only modify B while no overlay is mounted (review happens between
  commands, so serialize with the bash lock).
- Audit-log every accepted and rejected item.

4.10 Feedback to the agent
- After a review, tell the agent which files were rejected (for example as a
  short system or tool message in the next turn), so it does not silently
  redo them. This matches the existing rule that negative results go back to
  the model.

4.11 Commands and UI
- Check existing slash commands first and fit in. Suggested:
  /review   open the review of staged changes
  /merge    apply accepted changes (or make this the end of /review)
  /discard  throw away all staged changes (with confirmation)
- Show a small "N staged changes" indicator in the TUI header or status area
  while in Secure Mode.

4.12 /rewind and /revert in Secure Mode

Mechanism: snapshot B, not A.
- After every agent turn, snapshot the state of B (the staging dir).
  B holds only the agent's changes, so this is cheap. Use the existing
  content-addressed store so unchanged files are deduplicated.
- The B snapshot format MUST preserve overlay metadata: whiteouts
  (deleted files) and opaque directories. Git and the current CAS
  snapshotter cannot store character devices, so record them as
  manifest entries ("deleted", "opaque") and recreate them exactly on
  restore.
- Before every merge, snapshot A (already required in 4.9). This is
  what makes undoing a merge possible.
- Restore B only while no overlay is mounted (hold the bash lock).

/rewind to message M:
  = restore B to its snapshot at M, and undo every merge made after M.
  Resulting rules, per file:
  - First written to B AFTER M          -> discarded (did not exist at M).
  - In B at M, still staged now         -> stays in B, held for review.
  - In B at M, merged into A after M    -> merge undone in A, and the
                                           file is back in B for review.
  - In B at M, rejected after M         -> back in B for review (at M it
                                           had not been reviewed yet).
  - In B at M, edited again by the agent after M
                                        -> the version AS OF M goes back
                                           into B, not the latest version.

/revert:
  = undo the most recent merge only.
  - Files that merge wrote are restored in A from the pre-merge snapshot.
  - The reverted changes go back into B for re-review (not discarded;
    discarding is what /discard is for).   <- confirm with user

Undoing a merge must never silently overwrite the user's own edits:
  - Only touch files that the merge wrote.
  - Before restoring each one, check that A's current file still matches
    the hash the merge wrote. If it does not (the user edited it after
    the merge), show the diff and ask. Never overwrite silently.

Audit-log every rewind, revert and every file restored or discarded.

Tests:
  - rewind before a file existed -> file gone from B
  - rewind past a merge -> A restored, file back in B with the M version
  - rewind past a rejection -> file back in B
  - user edits A after a merge, then /revert -> ask, no silent overwrite
  - whiteouts and opaque dirs survive a B snapshot/restore round trip

=====================================================================
5. PHASES (EACH ONE: COMPILES, ALL TESTS PASS, NEW TESTS ADDED)
=====================================================================

Phase 1: Platform check + bwrap execution
  - Secure Mode flag, platform checks, fail closed.
  - Route Secure Mode bash through bwrap via the existing ExecBashContext
    path, with no network and a read-only workspace (no overlay yet).
  - Tests: write to the workspace fails, write to home fails, read ~/.ssh
    fails, network fails, normal read-only commands work.

Phase 2: Overlay + staging dir
  - Overlay per command, B outside the workspace, serialized commands.
  - read/write/edit tools follow B in Secure Mode (4.6).
  - Tests: the agent writes, then reads its own change back; A is unchanged
    on disk; B persists across commands; a deletion produces a whiteout.

Phase 3: Proxy + relay + domain allowlist (both modes)
  - Proxy, ask flow, Once/Session/Always, audit log, DNS after allow.
  - Secure Mode relay over a unix socket; Casual Mode proxy env vars.
  - Tests: allowed host works, denied host refused, unknown host asks,
    `curl --noproxy '*'` fails in Secure Mode, the denylist beats the
    allowlist.

Phase 4: Review + merge
  - Reading B (4.7), review UI (4.8), merge (4.9), agent feedback (4.10),
    commands (4.11).
  - Tests: diff is against the current A; a user edit after copy-up shows as
    removed lines; a changed-since-review file is re-asked; rejected files
    are removed from B and reported to the agent; merge can be reverted with
    the snapshotter; risky files get flagged.

Phase 5: Escape tests + docs
  - A test file whose only job is to try to escape: write outside the
    workspace, write to the Optine config dir, edit the allowlist, reach the
    network directly, follow a symlink out, read home, spawn a process that
    outlives the command. All must fail.
  - README section: what Secure Mode guarantees, what it does not (broad
    reads of mounted system paths, review fatigue, Casual Mode proxy is
    cooperative), and the Linux requirements.


=====================================================================
6. OPEN QUESTIONS: ASK ME, DO NOT DECIDE ALONE
=====================================================================

Q1. Default list of extra read-only paths for toolchains in home.
Q2. Whether "Always" domain approvals are per workspace (my default) or
    global.
Q3. Whether bulk groups (node_modules and so on) should be shown as one
    item, or hidden behind a toggle, as long as they still need an explicit
    decision.
Q4. Any existing behaviour you find that conflicts with this plan.


=====================================================================
7. DEFINITION OF DONE
=====================================================================

- Secure Mode refuses to start when the sandbox can't be built.
- With Secure Mode on, nothing the agent does changes the real workspace
  until I accept it in a review.
- Every network request from sandboxed bash goes through the proxy, and
  every decision is in the audit log.
- I can review every staged change against my current files, accept or
  reject each one, merge, and undo the merge.
- All existing tests still pass, and the new tests from every phase pass.

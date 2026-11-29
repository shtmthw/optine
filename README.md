# optine

optine is a local first, open source terminal agent for self hosted LLMs.
It runs locally, talks to Ollama or vLLM, and can also reach hosted models
through OpenRouter when you supply a key. It gives the model tools while
keeping every mutating action behind your approval.

## What optine does

optine opens on a launcher: the optine banner and the commands that start a
session. Type / to pick one from an interactive list, or type it out. /local
starts on a running local provider and /remote on a hosted OpenRouter model;
providers, models and connections are chosen from arrow-key lists, and API keys
are typed without being echoed. optine probes your models, checks whether they support tool
calling, and drops you into a terminal interface where the model can search the
web, read files, edit files, create files and run bash commands. Models with
native tool calling use it directly. Models without it fall back to a JSON
envelope protocol, so small local models get the same harness. Inside the
interface, /model switches the model and rewrites the session's system prompt
for the new tool mode. Every conversation is a session: history, the system
prompt and file snapshots are saved as you go, /resume brings one back after a
restart, /revert restores the files from the latest run, /rewind takes the
conversation and its files back to before one of your messages, and /compact
summarizes older messages when the context window fills up.

## Features

1. Provider loops for Ollama, vLLM and OpenRouter, with a JSON envelope fallback for models without native tool calling on all three
2. Five tools: web_search, read_file, bash, edit_file, write_file
3. A bash classifier that parses every command into the paths it touches and the effects it has, and denies anything it cannot analyze
4. Shared directory approvals for the file tools, plus session scoped grants per exact command and directory for bash
5. A JSONL audit log: every bash decision is recorded before the command runs, and edit_file and write_file record each denial and each change they make
6. Long term casual memory the model keeps in a plain file you can watch
7. In-session /model switching: optine re-probes the chosen model's tool support and context window and rewrites the session's system prompt for the matching protocol
8. A terminal interface with a / command palette (filtered as you type, arrow keys, tab to complete, clickable) that offers only the commands of the current session, local or remote, plus clickable approval prompts, interactive model, session, rewind and effort pickers, markdown output with tables and code blocks, side-by-side edit diffs and copy shortcuts. The conversation is rendered once and cached, so spinner ticks, typing and picker keys only redraw the rows that change, however long the session
9. Sessional memory: conversation history, the tool-call mode and the composed system prompt are saved under your user config directory and reloaded with /resume, including the snapshot backend chosen when the session started, and replayed in the TUI
10. Before/after file snapshots for every run and /revert to restore changed or deleted files from the latest run and remove files it created
11. /effort to set how hard the model reasons, on Ollama, vLLM and OpenRouter models that support it, saved with the session
12. /rewind to take the conversation and the files back to before any of your messages and edit it before sending again
13. Compaction: /compact, or automatically before any request that would fill three quarters of the context window, summarizes the older messages so the session can keep going
14. Context-window protection: tool output and pasted messages over a quarter of the window are saved in full and sent cut down, a long run clears its older tool results, and a request the provider rejects as too long is shrunk and resent
15. Secure Mode (/sandb, Linux): bash runs in a bubblewrap sandbox over a read-only workspace, every change the agent makes is staged outside it, and nothing reaches your files until you /review it and /merge it
16. A network proxy for bash in both modes: every host is allowed, denied or asked about, and every decision is audited

## The Planned Implementation Diagram.

![DIAGRAM](screenshots/Screenshot_20261112_110513.png)


## Requirements

1. Go 1.27.4, pinned in go.mod
2. Linux or macOS for the bash tool
3. Ollama running on localhost:11434, or vLLM on localhost:8000
4. For web_search: SearXNG on localhost:8080 (set SEARXNG_BASE_URL to point elsewhere); a Tavily key set with /connect adds Tavily as a second crawler
5. Optional: an OpenRouter API key, set with /connect, to run hosted models
6. Optional: git for the git-backed snapshot backend; without it, snapshots use a content-addressed store
7. For Secure Mode: Linux with bubblewrap 0.10 or newer, unprivileged user namespaces and overlayfs inside a user namespace (Linux 5.11 or newer); see Secure Mode below

## Build and run

```
go build -o optine ./cmd/agent
./optine
```

Type /local to start on a local model, or /remote to start on a hosted
OpenRouter model (set a key with /connect first). Typing / at the launcher or
inside a session lists the commands available there. Inside the interface,
/model switches models, /new starts an empty session, /resume reopens a saved
session, /revert restores files from the latest run, /redo puts that run's
changes back after a /revert, /rewind takes the conversation and files back
to before one of your messages, /compact summarizes the older messages,
/effort sets how hard the model reasons, and /quit exits optine;
ctrl+c leaves the session and returns to the launcher. /help lists every
command. Without a terminal (piped input), the launcher falls back to plain
lines and numbered lists.

## Sessions

Each conversation is a session with its own UID. The full history, in a
provider-neutral format, is saved after every run under your user config
directory, for example ~/.config/optine/sessions/ on Linux, along with the
provider, model, directory and prompt token count, and the session's
compactions (see Compaction). Sessions are written atomically, so quitting
early cannot leave half a file behind.

Run /resume before the terminal interface starts to load the newest saved
session for the current working directory. Inside the interface, /resume opens
an interactive picker of saved sessions showing each model, its number of user
turns and when it was last saved; picking one replaces the transcript with that
conversation, so the previous user and assistant messages are visible in
context. A session records the directory it started in, because both the tools
and the snapshot history belong to that working directory.

A session also stores its tool-call mode and its composed system prompt, so a
resumed run continues with the same protocol and prompt it was saved with.

The snapshot backend is chosen once when a session is created and stored with
it. Resuming never re-detects git, so a session created with git snapshots
keeps them, and a session created with content-addressed snapshots keeps those,
even if git is installed or removed later.

## System prompts

Each session has a single system prompt, composed from the tool protocol
(native tool calling or the JSON envelope), the available crawlers, the casual
memory notebook and the model's turn budget. It is written to the session file,
so a resumed run picks up the same prompt. optine rebuilds and re-saves it when
its inputs change: the notebook is edited, crawler availability changes, or
/model switches the model's tool support.

## Reverting files

optine captures the working directory before and after every agent run, using
the session's saved snapshot backend. /revert uses the latest complete pair to
put changed or deleted files back and remove files created by that run.
Snapshots belong to the session, so this works after /resume as long as you
are in the same directory. /revert only touches files; it does not remove
messages from the transcript. /redo undoes a /revert, putting the latest
run's changes back.

If the latest run has only a before snapshot or no snapshots at all, /revert
leaves the working directory alone and reports that there is no complete pair
to restore.

## Rewinding

/rewind opens a picker of the messages you sent in this session, newest
first. Picking one rewinds everything to just before it, at once: every run
from the picked message on is undone, newest first, the history is cut there
and saved, the conversation on screen is cut back, and that message is put
back in the prompt, so you can edit and resend it. In Secure Mode the merges
made since are undone too and the staged changes go back to how they were
when that message started, so nothing the rewound messages staged is left to
review or merge. The /rewind notice lists the files put back. A run without a
complete snapshot pair is reported and its files are left as they are.

A compaction that covers the picked message summarizes messages the rewind
removes, so it is dropped along with any later ones. The model then continues
from the newest compaction left, or from the full earlier messages if none is
left, and the /rewind notice says which. The rewind also removes the tool output
saved for the messages it takes back, and a message that was cut down for the
window comes back in the prompt in full.

## Compaction

A long session eventually fills the model's context window. Compaction
summarizes the oldest 80% of your messages, and the model is sent that summary
instead of them. The on-screen conversation and the saved history keep
everything.

It runs when you type /compact, before a message once the conversation fills
three quarters of the window, and before any request of a run that would.
During a run it compacts as often as it can; once only your current message
is left, it clears the run's older tool results instead, oldest first, each
saved in full under savedToolOutput. A later request that would still leave
under a tenth of the window for the reply is not sent and the run ends saying
so; a run's first request always goes out. If the provider rejects a request
as too long, the session is shrunk the same way and the request resent, up to
8 times a run.

The summary comes from a separate request with no tools, sized to fit the
window: tool output and arguments are cut down, a long history is summarized
in parts, a summary cut off at the length limit is asked for again at half the
length, and one that comes back too long is sent back once to be shortened.
Each compaction covers at least one message more than the last, never your
newest, and is saved numbered from 1, so a /rewind past the newest falls back
to an older one. /compact is refused right after a compaction.

## Large tool output

The results of one response may take a quarter of the window together (about
6 KB on 8,192 tokens, 96 KB on 131,072). Smaller results pass as they are; the
rest share what is left, and nothing is lost:

- read_file stops at the last whole line that fits and gives the model the
  start_line to read on from.
- Other output is saved in full to ~/.config/optine/savedToolOutput/<session>/
  and the model gets its start and end plus the path. Reading there needs no
  approval; writing there still asks.
- edit_file and write_file results are never cut.

A message you send over a quarter of the window is handled the same way, with
a line on screen saying so; /rewind to it puts the whole text back in the
prompt. The screen always shows results in full, and a /rewind removes the
output saved for the messages it takes back.

## Effort

/effort opens a picker of the reasoning levels the current model accepts, with
the current level first; /effort high sets one directly. default sends nothing
and lets the model decide, off turns reasoning off where the model allows it,
and models that can only switch thinking on or off get on and off instead of
levels. The level shows on the header line, is saved with the session and
comes back with /resume and /new. /model keeps it: a model that does not take
it gets nothing sent, and the level returns on the next model that does.

| Provider | Request field | Levels | How optine learns support |
| --- | --- | --- | --- |
| OpenRouter | reasoning.effort | the model's listed levels: minimal, low, medium, high, xhigh, max; off sends none | the model's reasoning entry in the catalog |
| Ollama | think | the model's levels, or on and off; off sends false | the thinking values from /api/show |
| vLLM | reasoning_effort | low, medium, high; off sends none | one short probe request when the model is picked |

vLLM must be started with --reasoning-parser for the probe to see reasoning,
and what each level does is up to the model's chat template. The model's
reasoning text is not shown in the interface.

## Copying text

Drag with the mouse over any text in the conversation to select it; it is
highlighted, and copied to the clipboard when you let go (the prompt row
says how much). A click, a key or a new drag ends the selection. On Linux
this needs wl-clipboard (Wayland) or xclip/xsel (X11). alt+c still copies
the agent's last reply.

## Approvals

When the model wants to run something risky, optine asks. Answer y to allow
it once, a to remember it, or anything else to deny. A granted bash command
is remembered as that exact command in that exact directory for this session,
never as the whole tool. For file tools, a approves that directory for all of
read_file, edit_file and write_file, and safe bash reads and writes there, for
the rest of the process. Sensitive file reads, edits and writes always prompt,
even when their directory is approved; bash refuses sensitive paths outright.
Reading optine's own saved tool output never prompts, since the model already
saw it; writing or deleting there still asks.

When bash reaches a host it has not reached before, the network proxy asks
too. In Casual Mode the prompt is the same y / a / n, where a allows that host
and port until optine exits. In Secure Mode it has four answers: y once, s for
the session, a always (saved for this workspace), n no. A no also holds until
optine exits, so one install cannot flood you with prompts.

## The safety model

The workspace root is set once at startup from your working directory, and
the model never chooses it. Every bash command is parsed into a list of
actions with read, write, delete, network and exec classes. Reads and writes
inside the workspace run without a prompt unless the path is sensitive, and
safe reads and writes are also allowed in directories you approve with a file
tool. Anything outside stays behind a prompt, except reads of optine's saved
tool output (symlinks resolved first); delete, network and exec actions
always ask because their effects cannot be fully known. File writes are create
only, and any symlink in the parent chain is rejected, so the model cannot
write through a link you never checked. Every bash decision is recorded
before the command runs, and if the record cannot be written, the command does
not run; its exit code is recorded once it finishes. edit_file and write_file
record each denial and, after the change, each edit or new file; read_file and
web_search are not recorded. Bash grants are exact and session scoped; directory approvals from file tools are
shared with the other file tools and safe bash reads and writes for the rest of
the process.

The audit log, the memory notebook, saved sessions, saved tool output and file
snapshots live in your user config directory under optine, for example
~/.config/optine/audit.jsonl, casualMemory.md, sessions/, savedToolOutput/ and
the snapshot stores on Linux.

## Secure Mode

Secure Mode is for letting the agent work without trusting what it runs.
Type /sandb in a session to turn it on. It stays on for that session: /new
and /resume keep it on, and a session saved in Secure Mode reopens in it.

In Secure Mode:

1. Every bash command runs in its own bubblewrap sandbox with new user, pid,
   ipc, network, uts and cgroup namespaces, no capabilities, and no way to
   make new user namespaces. When the command ends, everything it started
   ends with it.
2. Your workspace is the read-only lower layer of an overlay. Everything the
   agent creates, changes or deletes lands in a staging dir under
   ~/.config/optine/sandboxes/<session>/, outside the workspace. The agent
   sees your files with its own changes on top, across any number of
   commands and messages.
3. read_file, write_file and edit_file follow the same rules: they read the
   staged copy when there is one, write only into staging, refuse paths
   outside the workspace, and do not follow symlinks. read_file reads only
   what sandboxed bash could read. The one exception is the memory notebook
   (~/.config/optine/casualMemory.md): read_file and edit_file use it in
   place, without a prompt, as in Casual Mode. A symlink or hardlink in its
   place is refused.
4. Your home dir is an empty tmpfs inside the sandbox. Toolchain bin dirs
   listed in ~/.config/optine/sandbox.json are mounted read-only at their
   real paths; the defaults are ~/go/bin, ~/.cargo/bin, ~/.rustup,
   ~/.local/bin, ~/.nvm/versions, ~/.bun/bin and ~/.deno/bin. Entries that
   overlap credential dirs (~/.ssh, ~/.aws, ~/.config and so on) or optine's
   config are refused, and Secure Mode does not start. Tool caches (Go,
   npm, pip, cargo, yarn, bun) go to a per-session cache dir.
5. The sandbox has no network. A relay inside it, the optine binary itself,
   forwards 127.0.0.1:3128 to optine's proxy, and HTTP_PROXY, HTTPS_PROXY and
   ALL_PROXY point there. Tools that do not use HTTP proxies (plain ssh, raw
   sockets, UDP, most database drivers) fail, and that is intended.
6. The bash classifier and its prompts work as in Casual Mode, but they
   resolve paths through the sandbox's view, so a directory the agent created
   there exists for them too.
7. If the sandbox cannot be built, Secure Mode does not start and says why.
   bash never falls back to running unsandboxed.

The header shows "secure" and how many entries are staged. To bring changes
in:

1. /review lists every staged change, then shows each one as your file as
   it is right now beside the agent's version, hunk by hunk with line
   numbers, removed lines in red and added lines in green (stacked on
   screens under 100 columns). A line you changed after the agent copied the
   file shows as removed, so you see what a merge would overwrite. You
   accept, reject or skip each one. A rejected change is dropped from
   staging right away and your file is left as it is; only accepted
   changes are ever written to your workspace, and only after you confirm.
   Generated and dependency dirs (node_modules, build output, caches,
   gitignored dirs) are one item each, and so is a deleted or replaced
   directory, or a directory in place of a file, but each still needs your
   decision. Lists of files show eight rows; click "show more" under one to
   see the rest, "show fewer" to fold it. Risky changes are flagged: .git
   hooks and config, Makefiles and other build scripts, package.json, CI
   configs, .envrc, shell startup files, changed executable bits and
   symlinks that point outside the workspace. You may accept all plain
   source files at once, but only by choosing to.
2. /merge, and only /merge, writes the accepted changes into your
   workspace, after you confirm; /review only records your decisions, and
   accepted changes wait for /merge however many reviews you run. A file
   that changed since you reviewed it is not written; it is shown again for
   a fresh decision. Writes go through a temp file and rename, keep the
   staged mode, and never go through a symlink.
   The agent is told which changes you merged and which you rejected; like
   every such note (discards, reverts), it is saved with the session at
   once, so it still reaches the model if you quit and resume first.
3. /discard throws every staged change away, after you confirm.
4. /revert undoes the latest merge and puts its changes back into staging for
   another review; /redo applies it again. If you edited a merged file since,
   optine shows the diff and asks before replacing it, and a directory the
   merge created that you have put files in is kept.
5. /rewind also covers Secure Mode, at once when you pick the message:
   merges made after it are undone, and staging goes back to how it was
   when that message started.

Nothing is ever accepted by default.

What Secure Mode guarantees: the agent's bash and file tools cannot change
your workspace, your home dir, optine's config, the network allowlist or the
staging dir behind your back; nothing they stage reaches your files without
your decision on it; every network request from sandboxed bash goes through
the proxy; and every network, merge, reject, discard, revert and rewind
decision is in the audit log.

What it does not guarantee:

1. Reads are broad. Sandboxed bash can read your whole workspace, including
   .env files and other secrets in it, and the system dirs mounted
   read-only (/usr, parts of /etc). Anything it can read, it can send to a
   domain you allowed.
2. Review fatigue is real. A merge is only as safe as your reading of it;
   the risky flags help, but they are a short list.
3. web_search runs in optine itself, not in the sandbox. It asks before each
   search unless you chose always. The memory notebook is edited in place
   without review, and it is part of every future system prompt.
4. Editing your files while a sandboxed command is running is undefined
   overlay behaviour (it will not crash, but the command may see a mix). Edit
   between commands.
5. There is no seccomp filter yet (ptrace, process_vm_readv, io_uring and
   non-unix sockets are planned to be blocked).
6. Every run snapshots the staging dir, which reads every staged file; a very
   large staging dir (a fresh node_modules) makes that slower.

Linux requirements, checked by actually launching a test sandbox:

1. bubblewrap 0.10 or newer (/usr/bin/bwrap is preferred, then your PATH)
2. Unprivileged user namespaces. Ubuntu 24.04 and later block them through
   AppArmor (kernel.apparmor_restrict_unprivileged_userns=1) until bwrap has
   an AppArmor profile that allows them
3. overlayfs inside a user namespace, Linux 5.11 or newer, on a config dir
   filesystem with user.* xattrs (ext4, btrfs, xfs, tmpfs on 6.6+)

macOS and other systems run Casual Mode only.

## The network proxy

Both modes send bash's network traffic through one proxy built into optine,
for HTTP (absolute URLs) and HTTPS (CONNECT). Each request is decided by host
and port:

1. on the workspace's denylist: refused, even if it is also allowed
2. on the workspace's allowlist, or allowed earlier this session: allowed
3. anything else: asked about while the command runs, and denied when no
   command is running to ask for

Names are resolved only after a request is allowed, so the sandbox has no
DNS to leak data through, and a name that resolves to this machine is
refused (approve 127.0.0.1:port itself to reach a local server). The lists
live in ~/.config/optine/network/<id>.json, one file per workspace, outside
the workspace and never writable by the agent: {"allow": [...], "deny":
[...]}. "Always" saves an exact host:port. You may add a host without a port
or a wildcard such as *.example.com yourself.

In Casual Mode there is no sandbox, so the proxy is cooperative: bash is only
pointed at it through the proxy variables, and a tool that ignores them goes
straight out. /network in Casual Mode lets you allow every domain until
optine exits, for installs that reach many hosts; the denylist still applies.
Secure Mode ignores that switch and always asks.

## Project layout

1. internal/harnessCore, the provider agent loops, including recovery tests for malformed replies, plus keeping each request inside the context window and the tool output limit
2. internal/harnessSession, session history, system prompt cache and disk persistence
3. internal/harnessSnapshotter, git and content-addressed file snapshots plus revert
4. internal/harnessDispatch, tool call routing
5. internal/harnessPermissions, the classifier, path policies, approvals and the audit log
6. internal/harnessTools, tool execution
7. internal/harnessMemory, the casual memory notebook
8. internal/systemPrompts, prompt text
9. internal/approval, the "a human answer is needed" bridge between the harness and the active interface
10. internal/provider, server probing and capability checks
11. internal/dataTypes, the shared provider request, response and message types
12. internal/cli, the launcher, the provider, model and session pickers, and compaction
13. internal/tui, the terminal interface, the launcher widgets and the command palette
14. internal/slashCommands, the one list of slash commands per scope (launcher, local session, remote session) and mode (Casual, Secure)
15. internal/harnessSandbox, Secure Mode: the platform check, the bubblewrap profile, the staged view for the tools, review, merge and the staging history behind /revert and /rewind
16. internal/harnessProxy, the network proxy, the per-workspace allow and deny lists, and the relay that runs inside the sandbox
17. cmd/agent, the entry point that starts the launcher, or the network relay inside a sandbox

## Development

CI (.github/workflows/ci.yml) runs on every push and pull request:

1. gofmt, go vet, go test, go test -race and go build
2. golangci-lint v2.15.0 with govet, staticcheck and unused (.github/golangci.yml)
3. govulncheck

To run the same checks locally:

```
gofmt -l .
go vet ./...
go test -race ./...
golangci-lint run --config .github/golangci.yml ./...
```

The Secure Mode tests run real sandboxes and skip where bubblewrap cannot
run. TestRandomFlows checks random sequences of merges, reverts, redos,
rewinds and discards against a model; soak it with more of them:
OPTINE_FLOW_SEEDS=120 OPTINE_FLOW_STEPS=80 go test -run TestRandomFlows
./internal/harnessSandbox/

golangci-lint refuses to lint code that targets a newer Go than the one it
was built with. If it reports that its Go version is lower than the targeted
1.27.4, rebuild it with the current toolchain:
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0.

## Status

Alpha, built solo by Matthew Baroi. optine runs end to end on Ollama, vLLM and
OpenRouter, with five tools, approvals and an audit log, before/after
snapshots with /revert and /redo, /rewind for the conversation and its files,
compaction for long sessions, persisted sessions that survive restarts and
reopen through an interactive /resume picker, in-session /model and /effort
switching, and a cached terminal interface. Compaction and context-window
fitting are covered by tests against stand-in providers but not yet tried on
real models.

Known limits:

1. Ollama may silently cut a run's first request if it is over the window
2. The model's own tool calls are never cleared to save context
3. Saved tool output is only removed by /rewind
4. Compaction keeps the newest 20% of your messages whatever their size, so
   one large recent run can take several compactions to fit
5. In Casual Mode, bash safety rests on the command classifier and your
   approvals; Secure Mode (/sandb) adds the OS-level sandbox, on Linux only
6. Secure Mode has no seccomp filter yet

Planned next:

1. Secure Mode hardening: a seccomp filter
2. A compaction cutoff based on size rather than message count
3. Hosted OpenAI and Anthropic providers (their /connect keys are stored
   today, but those loops are still under development)
4. Multi model orchestration alongside task delegation. 
## License

MIT. See LICENSE.

<div align="center">

# optine

**A remote- and local-friendly agent harness for the terminal that bends itself to fit the model, the machine and the job.**
**Live: https://optine.podu.dev/**

[![CI](https://github.com/shtmthw/optine/actions/workflows/ci.yml/badge.svg)](https://github.com/shtmthw/optine/actions/workflows/ci.yml)
![Go 1.27.4](https://img.shields.io/badge/go-1.27.4-00ADD8)
![Status: alpha](https://img.shields.io/badge/status-alpha-7D56F4)
[![License: MIT](https://img.shields.io/badge/license-MIT-lightgrey)](LICENSE)

| 5 providers | 2 tool protocols | 5 tools | 2 safety modes | 815 passing tests | 9 direct dependencies |
| :---: | :---: | :---: | :---: | :---: | :---: |
| OpenRouter, OpenAI, Anthropic, Ollama, vLLM | native or JSON envelope | search, read, edit, write, bash | Casual or sandboxed Secure | 597 tests + 218 subtests | one Go binary |

</div>

![optine fixing a failing test: it edits ledger.py, shows the change side by side, then asks before running the tests](screenshots/session-fix-and-test.png)

optine is the **harness** around a language model: the loop that sends your
request, runs the tools the model asks for, and decides what it is allowed to
do. Point it at a 550B model on OpenRouter or a 12B model on your own GPU and
you get the same harness. It works out what the model in front of it can do
(native tool calls or not, how large its context window is, which reasoning
controls it takes) and reshapes itself around the answer. Mid-session,
`/model` moves you between hosted and local models and the harness reshapes
itself again.

Whatever the model, every risky action waits for your approval, every file
change can be undone, and with Secure Mode on, nothing the agent does reaches
your files until you have read it.

## It bends to fit

| What varies | How optine adapts |
| --- | --- |
| **The model's tool support** | Models with native tool calling get structured tools. Models without it get the same five tools through a [JSON envelope protocol](internal/provider/README.md#native-tool-calling-and-the-json-envelope), so a small local model works the same way. `/model` re-probes the new model and rewrites the system prompt when the protocol changes. |
| **The provider** | Each is probed its own way: Ollama's model capabilities, a real tool-call smoke test against vLLM, the catalogs of OpenRouter, OpenAI and Anthropic. `/model` in a `/remote` session lists every model your keys can use, in one picker with your local ones. |
| **The context window** | optine reads each model's real window (Ollama loads the model and reports it). Tool output is budgeted to a quarter of it, about 6 KB on an 8K model and 96 KB on a 128K one. Past three quarters it compacts, and if a provider still says "too long" it shrinks the request and sends it again, up to 8 times per run. |
| **Reasoning controls** | One `/effort` setting is mapped onto OpenRouter's and OpenAI's `reasoning.effort`, Anthropic's `output_config.effort`, Ollama's `think` or vLLM's `reasoning_effort`, using the levels each model actually accepts, or plain on/off. |
| **How much you trust the work** | **Casual Mode**: a bash classifier and approvals. **Secure Mode**: a sandbox that cannot write your workspace, with every change staged for `/review` and `/merge`. |
| **The machine** | Linux, macOS and Windows. Git-backed snapshots when git is installed, content-addressed ones when it is not. SearXNG or Tavily for search. Secure Mode uses the sandbox each system has: bubblewrap, Seatbelt, or a Windows account of its own. A full TUI in a terminal, plain lines when piped. Layouts fold down on narrow screens. |

## It earns trust, and shows its work

- **Every bash command is taken apart before it runs.** It is parsed into
  the paths it touches and its effects (read, write, delete, network, exec).
  Anything that cannot be analyzed, such as `$(...)`, loops, heredocs or
  background jobs, is denied rather than guessed at.
  [22 classifier tests](internal/harnessPermissions/commandClassifier_test.go)
- **The audit log is written first.** Each bash decision is recorded before
  the command runs, and if that record cannot be written, the command does
  not run. [How it works](internal/harnessPermissions/README.md#the-audit-log)
- **The sandbox is attacked in its own tests.** Seven escape tests run on
  every system, each in a real sandbox, and try a way out: writing outside
  the workspace, touching optine's own state, reading your home dir, opening a
  direct network connection, going through a symlink, outliving the command,
  and inheriting your environment. macOS and Windows have seven more each,
  such as launching apps through other services, reading another process's
  environment, or connecting with a token made for it.
  [escape_test.go](internal/harnessSandbox/escape_test.go) ·
  [macOS](internal/harnessSandbox/seatbelt_darwin_test.go) ·
  [Windows](internal/harnessSandbox/winuser_windows_test.go)
- **Undo is tested as a system, not as a feature.** `TestRandomFlows` runs
  random sequences of merges, reverts, redos, rewinds and discards (6 seeds ×
  45 steps by default) and checks every step against a model of the expected
  state. [random_flow_test.go](internal/harnessSandbox/random_flow_test.go)
- **Bad model output is expected.** Every loop is fed malformed bodies,
  broken envelopes and bad tool arguments: it corrects and recovers, or
  stops after 5 in a row. Interrupting during inference or during a tool
  still leaves a consistent saved history.
  [loopRecovery_test.go](internal/harnessCore/loopRecovery_test.go) ·
  [interrupt_test.go](internal/harnessCore/interrupt_test.go)
- **Long runs stay inside the window.** 21 tests cover mid-run compaction and
  context fitting: compacting as often as needed, clearing old tool results
  oldest first, never clearing what cannot be saved, and always sending a
  run's first request.
  [contextFit_test.go](internal/harnessCore/contextFit_test.go) ·
  [midRunCompact_test.go](internal/harnessCore/midRunCompact_test.go)

On this commit, `go test ./...` runs 597 tests and 218 subtests on Linux, all
passing, with Secure Mode's real-sandbox tests and an
[end-to-end run](cmd/agent/e2e_test.go) of the program in a real terminal
included. There are 22,209 lines of tests for 28,259 lines of production Go.
CI runs the suite on Linux, macOS and Windows, with and without the race
detector, and adds golangci-lint (staticcheck, unused) and govulncheck.

## Everything else you would expect

- **Undo for files and conversations.** Snapshots before and after every
  request give you `/revert` and `/redo`, and `/rewind` takes both the
  conversation and your files back to before any message.
- **Sessions that last.** Sessions are saved atomically and resumable with
  `/resume`. Oversized tool output is saved to disk instead of filling the
  context, and a memory notebook you can read carries what matters across
  sessions.
- **A network you control.** bash's traffic goes through optine's own proxy,
  which allows, denies or asks per host, and saves "always" per workspace.
- **A terminal UI worth using.** A `/` command palette, filterable pickers,
  side-by-side diffs, clickable approvals, rendered markdown, and a
  conversation that is cached so long sessions redraw only what changes.

## Quickstart

You need Go 1.27.4, a model (an OpenRouter key, a local server, or both), and
Linux, macOS or Windows 10 or newer. On Windows, install
[Git for Windows](https://git-scm.com/download/win) too: optine runs the
model's commands in its Git Bash.

```sh
git clone https://github.com/shtmthw/optine && cd optine
go build -o optine ./cmd/agent      # or: go build -o ~/.local/bin/optine ./cmd/agent
```

On Windows, name it `optine.exe`: `go build -o optine.exe ./cmd/agent`.

optine works in the directory you start it from, so start it inside your
project:

```sh
cd ~/code/my-project
/path/to/optine
```

**On a hosted model.** Type `/connect`, choose OpenRouter, OpenAI or Anthropic
and paste your key (it is not echoed), then type `/remote`. Inside the
session, `/model` lists every hosted, Ollama and vLLM model you can reach.

**On a local model.** Start Ollama (`ollama serve`, on `localhost:11434`) or
vLLM (on `localhost:8000`), then type `/local` and pick the server and the
model. optine checks whether the model supports tool calling and picks the
protocol for you.

**In Secure Mode.** Start a session and type `/sandb`. Linux needs bubblewrap
0.10 or newer. Windows needs a one-time setup, which `/sandb` offers to do and
which asks for administrator rights. macOS needs nothing.

Inside a session, type `/` for the command palette and press `esc` twice to
interrupt a run. `ctrl+c` goes back to the launcher and `/quit` exits.
`web_search` needs SearXNG on `localhost:8080` (or `SEARXNG_BASE_URL`), or a
Tavily key saved with `/connect`.

## A quick tour

These screenshots are real runs of this build in a terminal, on a small
Python project with a failing test. The model was
`nvidia/nemotron-3-ultra-550b-a55b:free` through OpenRouter.

**1. Fix a bug, with your approval before anything runs.** The request was
*"test_thousands_separator in test_ledger.py fails on amounts like
"$1,250.00". Find the bug in ledger.py (in this directory), fix it, then run
the tests with python3 -m unittest."* The screenshot at the top shows the
model's fix as a side-by-side diff. optine then stopped before
`python3 -m unittest`, because the command classifier cannot know what a
program does once it runs (`[exec]`). `y` allows it once, `a` allows this
exact command in this directory for the session, and anything else denies it.

**2. Start from the launcher, then pick any model.** `/` opens the palette,
filtered as you type. `/model` lists local Ollama models and hosted
OpenRouter models together.

<table>
  <tr>
    <td width="50%"><img src="screenshots/launcher.png" alt="The optine launcher with the command palette filtered to /re"></td>
    <td width="50%"><img src="screenshots/model-picker.png" alt="The /model picker filtered to gemma, listing local Ollama and hosted OpenRouter models"></td>
  </tr>
</table>

**3. Let the agent work without trusting it.** After `/sandb`, the agent was
asked to add a `--json` flag to `ledger.py`, add a test for it and run the
tests. It edited both files and ran the tests inside the sandbox, and the
project's files stayed untouched. `/review` then lists what it staged and shows each
change against your current file. Here the two source files were accepted,
the generated `__pycache__/` was rejected, and `/merge` wrote the accepted
changes into the workspace.

<table>
  <tr>
    <td width="50%"><img src="screenshots/secure-review-list.png" alt="Secure Mode review listing three staged changes with decide-each and accept-plain-files buttons"></td>
    <td width="50%"><img src="screenshots/secure-review-diff.png" alt="Secure Mode review showing ledger.py as a side-by-side diff with accept, reject and skip buttons"></td>
  </tr>
</table>

## Commands

| Where | Commands |
| --- | --- |
| Launcher | `/local` `/remote` `/connect` `/resume` `/help` `/funfact` `/quit` |
| Session | `/model` `/new` `/resume` `/revert` `/redo` `/rewind` `/effort` `/compact` `/help` `/quit` |
| Casual Mode only | `/sandb` turns on Secure Mode · `/network` switches between asking about each domain bash reaches and allowing them all |
| Secure Mode only | `/review` `/merge` `/discard` · `/revert` and `/redo` work on merges instead of runs |

Run `/help` anywhere to see what is available there.

## The design

![The optine design board: the harness between the user and the model, and the steps to a secure and confident harness](screenshots/design/overview.png)

optine was planned on this design board: the harness sits between you and
the model, and the core loop is built step by step from its tools, strict
security practices, resilience, observability, testing and context
management. The [design notes](docs/design/README.md)
have the full board and a readable copy of every box.

## Status

Alpha, built solo by Matthew Baroi. optine runs end to end on Ollama, vLLM
and OpenRouter. The OpenAI and Anthropic providers are new: they are tested
against stand-in servers and not yet on real models. Each part's README lists
its known limits. Next up: multi-model orchestration with task delegation.

## License

MIT. See [LICENSE](LICENSE).

## The parts of optine

Each part has its own README with the details.

| Part | What it covers |
| --- | --- |
| [Architecture and development](internal/README.md) | How a request flows through the packages, the project layout, CI and running the checks locally |
| [Launcher, commands and compaction](internal/cli/README.md) | `/local`, `/remote`, `/connect`, starting sessions, and summarizing long conversations |
| [Providers, models and effort](internal/provider/README.md) | Ollama, vLLM, OpenRouter, OpenAI and Anthropic, tool-support probing, `/model` and `/effort` |
| [The agent loop](internal/harnessCore/README.md) | Native tool calling and the JSON envelope, turn limits, interrupts, recovery, keeping requests inside the context window |
| [Tools](internal/harnessTools/README.md) | `web_search`, `read_file`, `edit_file`, `write_file` and `bash` |
| [Approvals and the safety model](internal/harnessPermissions/README.md) | The bash classifier, approval prompts, directory grants, sensitive paths and the audit log |
| [Secure Mode](internal/harnessSandbox/README.md) | The sandbox on each system, staging, `/review`, `/merge`, `/discard`, and what it does and does not guarantee |
| [Network proxy](internal/harnessProxy/README.md) | How bash's network traffic is allowed, denied or asked about, in both modes |
| [Sessions and rewinding](internal/harnessSession/README.md) | Saved sessions, `/resume`, `/new`, system prompts and `/rewind` |
| [Snapshots and reverting](internal/harnessSnapshotter/README.md) | Snapshots before and after each run, `/revert` and `/redo` |
| [Memory notebook](internal/harnessMemory/README.md) | The long-term notes the model keeps about you in a file you can read |
| [Terminal interface](internal/tui/README.md) | The palette, pickers, approval buttons, diff and review views, copying text |
| [Design notes](docs/design/README.md) | The original design board, box by box |

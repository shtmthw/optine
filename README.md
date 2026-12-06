<div align="center">

# optine

**A local-first terminal coding agent for self-hosted LLMs, built around a harness you can trust.**

[![CI](https://github.com/shtmthw/optine/actions/workflows/ci.yml/badge.svg)](https://github.com/shtmthw/optine/actions/workflows/ci.yml)
![Go 1.27.4](https://img.shields.io/badge/go-1.27.4-00ADD8)
![Status: alpha](https://img.shields.io/badge/status-alpha-7D56F4)
[![License: MIT](https://img.shields.io/badge/license-MIT-lightgrey)](LICENSE)

</div>

![optine fixing a failing test: it edits ledger.py, shows the change side by side, then asks before running the tests](screenshots/session-fix-and-test.png)

optine is the **harness** around a language model: the loop that sends your
request to the model, runs the tools it asks for, and decides what it is
allowed to do. It runs in your terminal, talks to **Ollama** or **vLLM** on
your machine (or **OpenRouter** when you add a key), and gives the model five
tools: `web_search`, `read_file`, `edit_file`, `write_file` and `bash`. Every
risky action waits for your approval, every file change can be undone, and models
without native tool calling get the same harness through a JSON protocol, so
small local models work too.

## Why optine

- **Local first.** Ollama and vLLM run on your machine. A hosted model is one
  `/connect` away, and `/model` switches between local and hosted models
  mid-session.
- **It asks before risky actions.** Every bash command is parsed into the
  paths it touches and its effects (read, write, delete, network, exec).
  Anything it cannot analyze is denied, and every decision goes into an
  audit log.
- **Secure Mode.** `/sandb` runs bash in a bubblewrap sandbox over a
  read-only workspace. Everything the agent changes is staged outside your
  files until you `/review` and `/merge` it.
- **Undo.** Snapshots before and after every request give you `/revert` and
  `/redo`, and `/rewind` takes both the conversation and your files back to
  before any message.
- **Long sessions.** Sessions are saved and resumable. `/compact` (or
  automatic compaction) summarizes old messages, oversized tool output is
  saved to disk instead of filling the context window, and a memory notebook
  you can read carries what matters across sessions.
- **A proper terminal UI.** A `/` command palette, pickers, side-by-side
  diffs, clickable approvals and rendered markdown.

## Quickstart

You need Go 1.27.4, Linux or macOS, and a model: a local server or an
OpenRouter key.

```sh
git clone https://github.com/shtmthw/optine && cd optine
go build -o optine ./cmd/agent      # or: go build -o ~/.local/bin/optine ./cmd/agent
```

optine works in the directory you start it from, so start it inside your
project:

```sh
cd ~/code/my-project
/path/to/optine
```

**On a local model.** Start Ollama (`ollama serve`, on `localhost:11434`) or
vLLM (on `localhost:8000`), then type `/local` and pick the server and the
model. optine checks whether the model supports tool calling and picks the
protocol for you.

**On a hosted model.** Type `/connect`, choose OpenRouter and paste your key
(it is not echoed), then type `/remote`. Inside the session, `/model` lists
every OpenRouter, Ollama and vLLM model you can reach.

**In Secure Mode (Linux).** Install bubblewrap 0.10 or newer, start a session
and type `/sandb`.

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
and OpenRouter. Each part's README lists its known limits. Next up: a
seccomp filter for Secure Mode, a compaction cutoff based on size, hosted
OpenAI and Anthropic providers (their `/connect` keys are already stored),
and multi-model orchestration with task delegation.

## License

MIT. See [LICENSE](LICENSE).

## The parts of optine

Each part has its own README with the details.

| Part | What it covers |
| --- | --- |
| [Architecture and development](internal/README.md) | How a request flows through the packages, the project layout, CI and running the checks locally |
| [Launcher, commands and compaction](internal/cli/README.md) | `/local`, `/remote`, `/connect`, starting sessions, and summarizing long conversations |
| [Providers, models and effort](internal/provider/README.md) | Ollama, vLLM and OpenRouter, tool-support probing, `/model` and `/effort` |
| [The agent loop](internal/harnessCore/README.md) | Native tool calling and the JSON envelope, turn limits, interrupts, recovery, keeping requests inside the context window |
| [Tools](internal/harnessTools/README.md) | `web_search`, `read_file`, `edit_file`, `write_file` and `bash` |
| [Approvals and the safety model](internal/harnessPermissions/README.md) | The bash classifier, approval prompts, directory grants, sensitive paths and the audit log |
| [Secure Mode](internal/harnessSandbox/README.md) | The bubblewrap sandbox, staging, `/review`, `/merge`, `/discard`, and what it does and does not guarantee |
| [Network proxy](internal/harnessProxy/README.md) | How bash's network traffic is allowed, denied or asked about, in both modes |
| [Sessions and rewinding](internal/harnessSession/README.md) | Saved sessions, `/resume`, `/new`, system prompts and `/rewind` |
| [Snapshots and reverting](internal/harnessSnapshotter/README.md) | Snapshots before and after each run, `/revert` and `/redo` |
| [Memory notebook](internal/harnessMemory/README.md) | The long-term notes the model keeps about you in a file you can read |
| [Terminal interface](internal/tui/README.md) | The palette, pickers, approval buttons, diff and review views, copying text |
| [Design notes](docs/design/README.md) | The original design board, box by box |

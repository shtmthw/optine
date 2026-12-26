# Architecture and development

[← back to the main README](../README.md)

optine is one Go binary (`cmd/agent`) built from the packages in this
directory. This page shows how a request moves through them, what each
package owns, and how to run the same checks as CI.

## How one request flows

```mermaid
flowchart TD
    U([You type a message]) --> TUI[tui: terminal interface]
    TUI --> CLI[cli: session runner and slash commands]
    CLI --> LOOP[harnessCore.AgentLoop]
    LOOP --> SNAP1[harnessSnapshotter: snapshot before]
    LOOP --> PROV{Native tool calling?}
    PROV -- yes --> NATIVE[native tool loop]
    PROV -- no --> ENV[JSON envelope loop]
    NATIVE --> HTTP[(Ollama / vLLM / OpenRouter / OpenAI / Anthropic)]
    ENV --> HTTP
    HTTP --> DISP[harnessDispatch: route the tool call]
    DISP --> PERM[harnessPermissions: classify, policy, audit]
    PERM -- needs a human --> APPR[approval → tui buttons]
    PERM -- allowed --> TOOLS[harnessTools: run the tool]
    TOOLS -- Secure Mode --> SBX[harnessSandbox: sandbox + staging]
    SBX -. network .-> PROXY[harnessProxy]
    TOOLS -. Casual Mode network .-> PROXY
    TOOLS --> RES[result back to the model]
    RES --> LOOP
    LOOP --> SESS[harnessSession: save history]
    LOOP --> SNAP2[harnessSnapshotter: snapshot after]
```

1. `cmd/agent` starts the launcher (`cli.Start`). For a Secure Mode sandbox
   the same binary is started as a helper instead: the network relay on Linux,
   the setup and the program that starts commands on Windows.
2. `/local` or `/remote` probes the provider and model, then
   `cli.RunAgentSession` creates or loads a session and hands the terminal to
   `tui.Run`.
3. Each message you send runs `harnessCore.AgentLoop`. It takes a snapshot
   of the workspace (or of the staging dir in Secure Mode), refreshes the
   system prompt if its inputs changed, and runs the native or envelope loop.
4. Every tool call goes through `harnessDispatch`, which applies the policy
   for that tool from `harnessPermissions`. When a person has to decide, the
   question goes through `approval` to the buttons in the TUI.
5. The loop ends with a final answer, an interrupt, or the turn limit. The
   history is saved, and an after-snapshot completes the pair that `/revert`
   and `/rewind` use.

## Packages

| Package | What it owns |
| --- | --- |
| `cmd/agent` | The entry point: the launcher, or a helper for a sandbox |
| [`cli`](cli/README.md) | The launcher, the provider, model and session pickers, slash commands in a session, compaction, Secure Mode commands |
| [`tui`](tui/README.md) | The terminal interface, the launcher widgets, the command palette, pickers and the review view |
| [`harnessCore`](harnessCore/README.md) | The provider agent loops, recovery from malformed replies, keeping requests inside the context window and the tool output limit |
| [`provider`](provider/README.md) | Server probing, model lists, tool-support and context-window checks, effort support |
| [`harnessDispatch`](harnessDispatch/dispatch.go) | Routes each tool call to its policy and tool, including the Secure Mode variants |
| [`harnessPermissions`](harnessPermissions/README.md) | The bash classifier, path policies, approvals, the audit log and optine's config paths |
| [`harnessTools`](harnessTools/README.md) | Running the five tools |
| [`harnessSandbox`](harnessSandbox/README.md) | Secure Mode: the platform checks, the sandbox for each system, the staged view, review, merge and staging history |
| [`harnessProxy`](harnessProxy/README.md) | The network proxy, the per-workspace allow and deny lists, and the relay inside the Linux sandbox |
| [`harnessSession`](harnessSession/README.md) | Session history, the system prompt cache, persistence, transcripts and rewind |
| [`harnessSnapshotter`](harnessSnapshotter/README.md) | Git-backed and content-addressed snapshots, revert and redo |
| [`harnessMemory`](harnessMemory/README.md) | The casual memory notebook |
| [`platform`](platform/platform.go) | What differs between Linux, macOS and Windows: which bash runs, killing a process tree, path spelling, links, file locks |
| `systemPrompts` | The prompt text: native and envelope protocols, crawlers, memory, `read_file` paging |
| `slashCommands` | The single list of slash commands per scope (launcher, local session, remote session) and mode (Casual, Secure); the palette and `/help` both read it |
| `approval` | The bridge between the harness asking "a person has to answer this" and whichever interface is active |
| `dataTypes` | Shared request, response, message, tool and config types |

## Where optine keeps its files

Everything lives in your user config directory under `optine`, for example
`~/.config/optine/` on Linux (it follows `XDG_CONFIG_HOME`),
`~/Library/Application Support/optine/` on macOS and `%AppData%\optine\` on
Windows. The other pages write the Linux path:

| Path | What |
| --- | --- |
| `auth.json` | API keys saved with `/connect` |
| `sessions/` | Saved sessions |
| `audit.jsonl` | The audit log |
| `casualMemory.md` | The memory notebook |
| `savedToolOutput/<session>/` | Tool output too large to send to the model in full |
| `gitBasedSnapshots/`, `nonGitBasedSnapshots/` | File snapshots |
| `sandboxes/<session>/` | Secure Mode staging, caches and history |
| `sandbox.json` | Toolchain directories the sandbox can read, and whether it may use localhost |
| `windows-sandbox.json` | Windows only: the Secure Mode account, with its password encrypted for you |
| `network/<id>.json` | Per-workspace network allow and deny lists |

## Development

CI ([`.github/workflows/ci.yml`](../.github/workflows/ci.yml)) runs on every
push and pull request:

1. `gofmt`, `go vet`, `go test`, `go test -race` and `go build`, on Linux,
   macOS and Windows, with Secure Mode set up on each
2. golangci-lint v2.15.0 with govet, staticcheck and unused
   ([`.github/golangci.yml`](../.github/golangci.yml)), once per system
3. govulncheck

To run the same checks locally:

```sh
gofmt -l .
go vet ./...
go test -race ./...
golangci-lint run --config .github/golangci.yml ./...
```

[`TestEndToEnd`](../cmd/agent/e2e_test.go) builds optine, starts it in a real
terminal (a pty, or a pseudo console on Windows) and works through a session
with a stand-in Ollama server as the model: tool calls, approvals, `/revert`,
`/redo`, `/quit` and `/resume`. It needs Ollama's port, 11434, and skips when
Ollama is running.

[`TestEndToEndSecureMode`](../cmd/agent/secure_e2e_test.go) does the same for
`/sandb`, `/review`, `/merge`, `/revert` and `/redo`.

The Secure Mode tests run real sandboxes and skip where the sandbox cannot
run: on Linux without bubblewrap, on Windows without the setup, which
`go run ./cmd/agent sandbox-setup` does as administrator. With
`OPTINE_REQUIRE_SECURE=1` they fail instead. `TestRandomFlows` checks random sequences of merges, reverts, redos,
rewinds and discards against a model of the expected state. To run it longer:

```sh
OPTINE_FLOW_SEEDS=120 OPTINE_FLOW_STEPS=80 go test -run TestRandomFlows ./internal/harnessSandbox/
```

golangci-lint refuses to lint code that targets a newer Go than the one it
was built with. If it reports that its Go version is lower than the targeted
1.27.4, rebuild it with the current toolchain:

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
```

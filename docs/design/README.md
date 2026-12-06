# Design notes

[← back to the main README](../../README.md)

optine was planned on an Excalidraw board. This page has the board and a
readable copy of each box, next to the part of optine that implements it
today. The board is the plan; where the code differs, the part READMEs
describe what was built.

## The whole board

[![The full design board](../../screenshots/design/board.png)](../../screenshots/design/board.png)

Click the image for the full-size version. The left side holds traces from an
LLMOps tracing experiment; the boxes in the middle and on the right are the
plan for the harness.

## The idea

![The harness between the user and the LLM, and the steps to a secure and confident harness](../../screenshots/design/overview.png)

The harness sits between you and the model: your input goes in, the model's
output comes back, and the two together make an agent. The core loop is
built up from six steps: its tools, strict security practices, resilience,
observability, testing, and context and token management.

| Step on the board | Where it lives in optine | Status |
| --- | --- | --- |
| The core loop of the harness | [The agent loop](../../internal/harnessCore/README.md) | Built |
| The tools the harness uses | [Tools](../../internal/harnessTools/README.md) | Built: five built-in tools; MCP servers are not supported yet |
| Strict security practices | [Approvals](../../internal/harnessPermissions/README.md), [Secure Mode](../../internal/harnessSandbox/README.md), [network proxy](../../internal/harnessProxy/README.md) | Built; seccomp is planned |
| Resilience and graceful error handling | [Recovery](../../internal/harnessCore/README.md#recovery), [snapshots](../../internal/harnessSnapshotter/README.md) | Built |
| Observe and log the whole pipeline | The [audit log](../../internal/harnessPermissions/README.md#the-audit-log) | Partly built: OpenTelemetry tracing is not implemented |
| Testing | [Development](../../internal/README.md#development) | Partly built: unit, recovery, sandbox-escape and random-flow tests; golden-transcript tests are not written yet |
| Context window and token management | [Compaction](../../internal/cli/README.md#compaction), [context fitting](../../internal/harnessCore/README.md#keeping-requests-inside-the-context-window) | Built |
| Total session and casual memory | [Sessions](../../internal/harnessSession/README.md), [memory notebook](../../internal/harnessMemory/README.md) | Built: sessions are saved as files; no RAG or vector-search layer |

## Box by box

### Defensive security handling by the harness

<img src="../../screenshots/design/security.png" width="560" alt="Ten foundational security rules for the harness">

Built in optine as: the model's output is never trusted
([approvals](../../internal/harnessPermissions/README.md)); policy is
enforced outside the model and denies by default; prompts show the exact
command; bash can run in a sandbox ([Secure Mode](../../internal/harnessSandbox/README.md));
paths are resolved through `..` and symlinks before they are checked;
outbound requests go through a [proxy](../../internal/harnessProxy/README.md);
turns, command time and output size are capped; every decision is recorded;
and snapshots let any change be rolled back.

### Permission middleware (policy layer)

<img src="../../screenshots/design/permissions.png" width="420" alt="The permission middleware: one choke point every tool call passes through">

Built in optine as: `internal/harnessDispatch` is the one choke point every
tool call passes through, and `internal/harnessPermissions` holds the
policies it applies. See [approvals and the safety model](../../internal/harnessPermissions/README.md).

### The tools the harness holds

<img src="../../screenshots/design/tools.png" width="560" alt="The tools the harness holds">

Built in optine as: [five tools](../../internal/harnessTools/README.md),
`web_search`, `read_file`, `edit_file`, `write_file` and `bash`.

### Graceful error handling, re-trying and exit

<img src="../../screenshots/design/errors.png" width="560" alt="Graceful error handling, re-trying and exit">

Built in optine as: malformed replies are corrected and retried, a
too-long request is shrunk and sent again, a run has a turn budget, and an
interrupt stops at a safe point and saves the session. See
[recovery](../../internal/harnessCore/README.md#recovery).

### Context window and token management

<img src="../../screenshots/design/context.png" width="560" alt="Context window and token management">

Built in optine as: [compaction](../../internal/cli/README.md#compaction)
and the [context-window checks](../../internal/harnessCore/README.md#keeping-requests-inside-the-context-window)
before each request, plus saving oversized tool output to disk.

### Total session memory and casual memory

<img src="../../screenshots/design/memory.png" width="760" alt="Total session memory and casual memory handling across all sessions">

Built in optine as: [saved sessions](../../internal/harnessSession/README.md)
with `/resume`, and the [memory notebook](../../internal/harnessMemory/README.md),
a plain file the model curates and you control.

### Harness behaviour testing and evaluation

<img src="../../screenshots/design/testing.png" width="560" alt="Harness behaviour testing and evaluation">

Partly built: tests against stand-in providers cover malformed replies,
recovery, compaction and context fitting, and the Secure Mode tests run real
sandboxes. Golden-transcript tests are still to come.

### Observing the agent using LLMOps tracing

<img src="../../screenshots/design/observe.png" width="560" alt="Observing the agent using LLMOps tracing">

Not built yet. Today the [audit log](../../internal/harnessPermissions/README.md#the-audit-log)
records every bash, file-change, network and Secure Mode decision.

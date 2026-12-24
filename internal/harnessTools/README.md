# Tools

[← back to the main README](../../README.md)

The model gets five tools. `internal/harnessTools` runs them; every call is
first routed by `internal/harnessDispatch` through the policies in
[approvals and the safety model](../harnessPermissions/README.md). In
[Secure Mode](../harnessSandbox/README.md) the same tools work on the
sandbox's staged view instead of your files.

| Tool | Arguments | What it does |
| --- | --- | --- |
| `web_search` | `query`, `crawler` | Searches the web through SearXNG or Tavily |
| `read_file` | `path`, optional `start_line`, `end_line` | Reads a window of lines from a file |
| `edit_file` | `path`, `old_string`, `new_string`, optional `append` | Replaces one exact block of text in an existing file, or appends to it |
| `write_file` | `path`, `content` | Creates a new file |
| `bash` | `command`, `description`, optional `timeout_ms` | Runs a shell command in the workspace |

## web_search

The model picks the backend with the required `crawler` argument:

- `searxng`: your own SearXNG instance on `localhost:8080`, or the URL in
  `SEARXNG_BASE_URL`. Private and without a quota.
- `tavily`: Tavily's hosted search, with the key saved through `/connect`.
  Better ranked, but the query goes to a third party.

The system prompt lists which crawlers are available in the session. Each
search asks for approval until you answer `a` (always) for the session.
`web_search` runs inside optine itself, not in the sandbox.

## read_file

Reads lines from a file, from line 1 unless `start_line` and `end_line` ask
for a window. When the output would not fit the tool-output budget, it stops
at the last whole line that fits and tells the model the `start_line` to
continue from (see [large tool output](../harnessCore/README.md#large-tool-output)).
Reads inside the workspace and approved directories run without a prompt,
sensitive files always ask, and reading optine's own saved tool output never
asks.

## edit_file

Replaces `old_string`, which must occur exactly once in the file, with
`new_string`; with `append: true` it adds `new_string` to the end instead.
The change is written atomically, under a lock on a hidden sidecar file next
to it (`.name.lock`), so two editors cannot interleave. On Windows, where git
checks text files out with CRLF line endings, an edit to such a file matches
and writes CRLF even though the model writes `\n`. The interface shows
every edit as a side-by-side diff of the old and new lines with line numbers.
Each edit, and each denied edit, is recorded in the audit log.

## write_file

Creates a new file and refuses to overwrite one that exists; changes to
existing files go through `edit_file`. A symlink as the target or anywhere
in the parent chain is rejected, so the model cannot write through a link
you never checked. Each
new file, and each denial, is recorded in the audit log.

## bash

Runs one command line in the workspace root; `cd` does not carry over to the
next call. Commands are kept simple so they can be checked before they run:
plain commands joined with `&&`, `||`, `;` or `|`, with redirects such as `>`
and `2>&1`. Command substitution, backticks, variables, loops, `if`,
subshells, heredocs, background jobs and brace expansion are rejected.

- The default timeout is 30 seconds. The model can ask for up to 60 minutes
  with `timeout_ms` for installs and builds. Nothing is left running: every
  command is stopped at its timeout, and an interrupt kills its whole
  process group (on Windows, its job object).
- On Windows the commands run in Git Bash, found through `git` on your `PATH`
  or where the installer put it. The `bash` in System32 is never used: it runs
  inside WSL, on another filesystem. Without Git for Windows, bash is
  unavailable and says so; the other tools work.
- Every command is classified before it runs. Safe reads and writes inside
  the workspace run at once; anything else asks. See
  [the bash classifier](../harnessPermissions/README.md#the-bash-classifier).
- Network traffic goes through [optine's proxy](../harnessProxy/README.md).
- The model's `description` is shown in the approval prompt next to the
  exact command and the classifier's reason for asking.
- The output ends with the command's exit code.

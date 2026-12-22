# Terminal interface

[← back to the main README](../../README.md)

`internal/tui` is optine's terminal interface, built with Bubble Tea and
Lip Gloss. It has two halves: the launcher widgets (the command prompt, the
arrow-key lists and the hidden key prompt) and the full-screen session view.

![A session: the edit_file diff, the bash call and an approval prompt](../../screenshots/session-fix-and-test.png)

## The session view

- **Header.** The title, then the provider, model, `/effort` level, Secure
  Mode state and session UID in the middle, and the directory at the right.
  Each part shrinks to a shorter form on narrow terminals.
- **Conversation.** Your messages, the agent's replies rendered as Markdown
  (headings, lists, tables, quotes, code blocks and inline code), and a view
  for each tool call:
  - `read_file` shows the file with line numbers,
  - `edit_file` shows the old and new lines side by side, in red and green,
    with line numbers,
  - `write_file` shows the new file in a file view,
  - `bash` shows the command and its output in a grey block, ending with the
    exit code in green, or in red when the command failed,
  - `web_search` shows only its query.
- **Approvals.** When the harness needs a decision, the prompt shows what is
  being asked and why, with clickable buttons such as `[y] once`,
  `[a] always` and `[N] no`. Type the key and press enter, or click. Buttons
  that do not fit one row wrap onto the next.
- **Secure Mode review.** `/review` draws the list of staged changes and
  each change as colored side-by-side diff blocks, stacked on screens
  narrower than 100 columns. Once answered, the diffs disappear and only a
  compact outcome list stays in the conversation. See
  [Secure Mode](../harnessSandbox/README.md).

## Keys

| Key | What it does |
| --- | --- |
| `/` | Open the command palette: filtered as you type, arrow keys to move, `tab` to complete, `enter` to run, clickable |
| `esc` `esc` | Interrupt the running agent (the first press arms it for 3 seconds) |
| `pgup` / `pgdn`, mouse wheel | Scroll the conversation |
| `alt+c` | Copy the agent's last reply |
| `ctrl+c` | Leave the session and go back to the launcher |
| `/quit` | Exit optine |

The palette offers only the commands of the current session: local or
remote, Casual or Secure. `/help` lists the same commands in the
conversation.

## Pickers

`/model`, `/resume`, `/rewind` and `/effort` open a picker over the
conversation. Type to filter, move with the arrow keys, pick with `enter` or
a click, and cancel with `esc`. The box shrinks to fit narrow and short
terminals.

![The /model picker filtered to gemma](../../screenshots/model-picker.png)

## Copying text

Drag with the mouse over any text in the conversation to select it. The
selection is highlighted and copied to the clipboard when you let go, and the
prompt row says how much was copied. A click, a key or a new drag ends the
selection. On Linux this needs `wl-clipboard` (Wayland) or `xclip`/`xsel`
(X11).

## Rendering

Each message is rendered once and cached, so spinner ticks, typing and new
messages only draw what changed, however long the session gets. While you are
scrolled up, new output leaves the text you are reading in place and the
prompt row says how much there is below.

Text is measured in terminal cells, so Chinese, Japanese, Korean and emoji
keep panels and tables aligned. Nothing from a tool, a file or a model can
send control codes to your terminal: `bash` output loses its colors and
cursor movement, and everywhere else, reviews included, control characters
show as symbols such as `␛`. Colors adapt to light and dark terminals.

Log lines from the harness are forwarded into the view, and approval
questions come in through `internal/approval` rather than by matching text.

## The launcher

Before a session exists, optine prints the banner and runs one small inline
program per question: the `>` command prompt with its palette, arrow-key
lists for providers, models and connections, and a hidden prompt for API
keys. Each one leaves a one-line record of the answer behind, so the
terminal reads like a transcript. Without an interactive terminal these fall
back to plain lines and numbered lists.

![The launcher](../../screenshots/launcher.png)

# Memory notebook

[← back to the main README](../../README.md)

optine gives the model a long-term memory that lasts across sessions: a plain
Markdown file at `~/.config/optine/casualMemory.md`. It is not a log of every
conversation. The model keeps short notes about what matters, such as what
you are working on, your name, and what you like and dislike, and uses them
to personalize later sessions.

## How it works

- The notebook's contents are added to every
  [system prompt](../harnessSession/README.md#system-prompts), together
  with its path, so the model knows it exists and can update it with
  `edit_file`. An empty notebook still shows up, as "nothing stored yet".
- Up to 4,000 characters are shown in the prompt, so the notebook cannot
  fill the context window.
- Past a soft budget of 750 KB, the prompt shows only a preview and asks the
  model to compact the notebook (delete stale entries, tighten wording,
  remove duplicates) before storing anything new. Writes are never rejected.
- When the notebook changes, the system prompt is rebuilt before the next
  run.

## It stays yours

The notebook is an ordinary file. Open it, edit it, delete lines from it, or
empty it whenever you like; the next run picks up what is there.

In [Secure Mode](../harnessSandbox/README.md), `read_file` and `edit_file`
use the notebook in place, without a prompt and without staging, as in
Casual Mode. A symlink or hardlink in its place is refused. Because it is
edited without review and becomes part of every future system prompt, it is
listed among the things Secure Mode does not guarantee.

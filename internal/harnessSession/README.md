# Sessions and rewinding

[← back to the main README](../../README.md)

Every conversation in optine is a session. `internal/harnessSession` holds
its history in a provider-neutral format, its system prompt, and the code
that saves, lists, reloads and rewinds it.

## What a session stores

Each session has its own UID, shown in the header. After every run it is
saved under `~/.config/optine/sessions/` on Linux
([elsewhere on macOS and Windows](../README.md#where-optine-keeps-its-files)),
with:

- the full history, in a provider-neutral format,
- the provider, model, working directory and prompt token count,
- the tool-call mode (native or JSON envelope) and the composed system
  prompt, so a resumed run continues with the same protocol and prompt,
- the snapshot backend chosen when the session started (see
  [snapshots](../harnessSnapshotter/README.md)),
- its `/effort` level, its compactions, and whether it is in Secure Mode.

Sessions are written atomically, so quitting early cannot leave half a file
behind. An interrupted run is saved too, marked so the model knows it did
not finish.

## Resuming and starting over

- **`/resume` in the launcher** loads the newest session saved for the
  current directory.
- **`/resume` in a session** opens a picker of saved sessions with each
  one's model, number of messages and when it was last saved. Picking one
  replaces the conversation on screen with that session's.
- **`/new`** starts an empty session in the same directory, with the same
  model and effort level.

A session records the directory it started in, because both the tools and
the snapshot history belong to that directory. Secure Mode stays on across
`/new` and `/resume`: a Casual session opened from a Secure one is switched
to Secure Mode, and a Secure session never opens without its sandbox. A
session whose saved compactions no longer match its history is refused
rather than sending the model half a conversation.

## System prompts

Each session has a single system prompt, built from the tool protocol
(native tool calling or the JSON envelope), the available web search
crawlers, the [memory notebook](../harnessMemory/README.md) and the model's
turn budget. It is saved with the session, so a resumed run picks up the
same prompt. optine rebuilds and saves it again when one of those inputs
changes: the notebook is edited, crawler availability changes, or `/model`
switches to a model with a different tool protocol.

## Rewinding

`/rewind` opens a picker of the messages you sent in this session, newest
first. Picking one rewinds everything to just before it, at once:

1. every run from the picked message on is undone, newest first, using its
   [snapshots](../harnessSnapshotter/README.md),
2. the history is cut there and saved, and the conversation on screen is cut
   back,
3. the picked message is put back in the prompt, so you can edit it and send
   it again.

In Secure Mode, merges made since then are undone too, and the staged
changes go back to how they were when that message started, so nothing the
rewound messages staged is left to review or merge. The `/rewind` notice
lists the files it put back. A run without a complete snapshot pair is
reported and its files are left as they are.

A [compaction](../cli/README.md#compaction) that covers the picked message
summarizes messages the rewind removes, so it is dropped, along with any
later ones. The model then continues from the newest compaction left, or
from the full earlier messages if none is left, and the notice says which.
The rewind also removes the tool output saved for the messages it takes back,
and a message that was cut down to fit the window comes back in the prompt
in full.

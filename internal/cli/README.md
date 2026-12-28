# Launcher, commands and compaction

[← back to the main README](../../README.md)

`internal/cli` is the glue between you and the harness. It runs the launcher,
starts and switches sessions, handles the slash commands typed inside a
session, and compacts long conversations.

![The optine launcher with the command palette filtered to /re](../../screenshots/launcher.png)

## The launcher

optine opens on a banner and the commands that start a session. Type `/` to
pick one from an interactive list (filtered as you type, arrow keys, `tab` to
complete), or type it out.

| Command | What it does |
| --- | --- |
| `/local` | Pick a local server (Ollama on `localhost:11434`, vLLM on `localhost:8000`) and a model, then start a session |
| `/remote` | Check your OpenRouter, OpenAI or Anthropic key and start a session on a hosted model; `/model` then switches |
| `/connect` | Save an API key for OpenRouter, Tavily, OpenAI or Anthropic. The key is typed without being echoed. |
| `/resume` | Reopen the newest session saved for the current directory |
| `/help`, `/funfact`, `/quit` | List the commands, a fact about who built optine, exit |

Providers, models and connections are picked from arrow-key lists. Before a
session starts, optine probes the model: it checks whether it supports native
tool calling (see [providers](../provider/README.md)), reads its context
window (Ollama loads the model to do this), and checks which `/effort`
levels it accepts.

A machine can come with a model for whoever uses it, as the website's browser
sessions do: with `OPTINE_SHARED_MODEL=1` set and no key saved, `/remote`
starts on the vLLM server on `localhost:8000` instead of asking for a key, and
`/local` does not ask which Ollama model to use when there is only one.

Without a terminal (piped input), the launcher falls back to plain lines and
numbered lists.

## Inside a session

`ctrl+c` leaves the session and returns to the launcher, and `/quit` exits
optine from anywhere. The launcher commands (`/local`, `/remote`,
`/connect`) are refused inside a session. The session commands are:

| Command | What it does | Details |
| --- | --- | --- |
| `/model` | Switch model; optine re-probes tool support and the context window and rewrites the system prompt for the new protocol | [providers](../provider/README.md) |
| `/new` | Start an empty session in the same directory, with the same model and effort | [sessions](../harnessSession/README.md) |
| `/resume` | Pick a saved session to reopen | [sessions](../harnessSession/README.md) |
| `/revert`, `/redo` | Undo or redo the file changes of the latest request | [snapshots](../harnessSnapshotter/README.md) |
| `/rewind` | Take the conversation and files back to before one of your messages | [sessions](../harnessSession/README.md) |
| `/effort` | Set how hard the model reasons | [providers](../provider/README.md) |
| `/compact` | Summarize the older part of the conversation | below |
| `/sandb` | Turn on Secure Mode | [Secure Mode](../harnessSandbox/README.md) |
| `/network` | Casual Mode: ask about each domain bash reaches, or allow them all | [network proxy](../harnessProxy/README.md) |
| `/review`, `/merge`, `/discard` | Secure Mode: decide on, write in, or throw away staged changes | [Secure Mode](../harnessSandbox/README.md) |

Local sessions (`/local`) list only local models in `/model`; remote
sessions (`/remote`) list the models of every hosted
provider you saved a key for as well. The list of commands for
each kind of session and mode comes from `internal/slashCommands`, so the
palette, `/help` and the launcher never disagree.

## Compaction

A long session eventually fills the model's context window. Compaction
summarizes the older part of the conversation, and the model is sent that
summary instead of it. The conversation on screen and the saved history keep
everything.

The cut goes by size, not by number of messages. Your newest message is
always kept word for word. Older ones are kept too, newest first, until
everything kept reaches a fifth of the uncompacted conversation or a fifth
of the window. A large recent run is therefore summarized at once.

It runs:

- when you type `/compact`,
- before a message, once the conversation fills three quarters of the window,
- before any request in a run that would fill three quarters of the window.

During a run it compacts as often as it can. Once only your current message
is left, it clears the run's older tool results instead, oldest first, and
saves each in full under `savedToolOutput`. A later request that would still
leave less than a tenth of the window for the reply is not sent, and the run
ends saying so; a run's first request always goes out. If the provider
rejects a request as too long, the session is shrunk the same way and the
request is sent again, up to 8 times per run.

The summary comes from a separate request with no tools, sized to fit the
window. Tool output and arguments are cut down, a long history is summarized
in parts, a summary cut off at the length limit is asked for again at half
the length, and one that comes back too long is sent back once to be
shortened. Each compaction covers at least one more message than the last
one and never your newest message. Compactions are saved numbered from 1, so
a `/rewind` past the newest falls back to an older one. `/compact` is refused
right after a compaction.

### Known limits

1. The model's own tool calls are never cleared to save context.
2. Compaction and context fitting are covered by tests against stand-in
   providers but have not yet been tried much on real models.

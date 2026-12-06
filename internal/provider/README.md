# Providers, models and effort

[← back to the main README](../../README.md)

optine talks to three kinds of model server. `internal/provider` probes them:
it lists their models, finds out whether a model can call tools natively,
reads its context window and learns which reasoning levels it accepts. The
request loops themselves live in [the agent loop](../harnessCore/README.md).

![The /model picker filtered to gemma, listing local Ollama models and hosted OpenRouter models](../../screenshots/model-picker.png)

## Providers

| Provider | Where | Tool support | Context window |
| --- | --- | --- | --- |
| Ollama | `localhost:11434` | the model's `tools` capability from `/api/show` | the model is loaded, then its real context length is read from `/api/ps` |
| vLLM | `localhost:8000` | one short smoke-test request that asks the model to call a test tool | `max_model_len` from the server |
| OpenRouter | hosted, needs a key from `/connect` | `tools` in the model's supported parameters | the catalog's `context_length` |

`/local` starts on Ollama or vLLM. `/remote` validates your OpenRouter key,
loads the catalog of models your account can use and starts on the first
one; use `/model` to pick another.

## Native tool calling and the JSON envelope

A model with native tool calling gets the tools as structured tool
definitions. A model without it (for example `gemma3` on Ollama) gets the
same five tools through a JSON envelope protocol described in its system
prompt: each reply must be exactly one JSON object, either a tool call or a
final answer.

```json
{ "type": "tool_call", "tool": "read_file", "arguments": { "path": "main.go" } }
{ "type": "final_answer", "content": "..." }
```

optine asks Ollama for JSON output and vLLM and OpenRouter for a JSON
`response_format`, and asks the model to send a malformed envelope again
(see [recovery](../harnessCore/README.md#recovery)). The launcher tells you
which protocol the session uses.

## Switching models with `/model`

`/model` opens a picker of every model you can reach, filtered as you type.
In a `/local` session that is your Ollama and vLLM models; in a `/remote`
session OpenRouter's models are listed too. Picking one:

1. probes its tool support and context window (an Ollama model is loaded
   first, with a loading row on screen),
2. rewrites the session's system prompt if the tool protocol changes,
3. keeps your `/effort` level, sending it only to models that accept it.

## Effort

`/effort` opens a picker of the reasoning levels the current model accepts,
with the current level first; `/effort high` sets one directly. `default`
sends nothing and lets the model decide, and `off` turns reasoning off where
the model allows it. Models that can only switch thinking on or off get `on`
and `off` instead of levels. The level shows in the header, is saved with the
session, and comes back with `/resume` and `/new`.

| Provider | Request field | Levels | How optine learns support |
| --- | --- | --- | --- |
| OpenRouter | `reasoning.effort` | the model's listed levels: minimal, low, medium, high, xhigh, max; off sends none | the model's reasoning entry in the catalog |
| Ollama | `think` | the model's levels, or on and off; off sends false | the thinking values from `/api/show` |
| vLLM | `reasoning_effort` | low, medium, high; off sends none | one short probe request when the model is picked |

vLLM must be started with `--reasoning-parser` for the probe to see
reasoning, and what each level does is up to the model's chat template. The
model's reasoning text is not shown in the interface.

## Hosted OpenAI and Anthropic

`/connect` already stores OpenAI and Anthropic keys, but their providers are
still in development. Choosing them in `/remote` says so.

## Known limits

1. Ollama may silently cut a run's first request if it is longer than the
   window.

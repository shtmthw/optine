# Providers, models and effort

[← back to the main README](../../README.md)

optine talks to five kinds of model server. `internal/provider` probes them:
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
| OpenAI | hosted, needs a key from `/connect` | every GPT text model it lists | a table in `openai.go`, since the API does not report it |
| Anthropic | hosted, needs a key from `/connect` | every Claude model it lists | `max_input_tokens` from the Models API |

`/local` starts on Ollama or vLLM. `/remote` validates the key of the provider
you pick and loads the models your account can use. With OpenRouter it starts
on the first one; with OpenAI and Anthropic you choose. Use `/model` to pick
another.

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
session the models of every hosted provider you saved a key for are listed too. Picking one:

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
| OpenAI | `reasoning.effort` | the model's levels: low to max; off sends none | the table in `openai.go` |
| Anthropic | `output_config.effort`, and `thinking` for off | the model's levels: low to max, and off where thinking can be turned off | the model's capabilities from the Models API |
| Ollama | `think` | the model's levels, or on and off; off sends false | the thinking values from `/api/show` |
| vLLM | `reasoning_effort` | low, medium, high; off sends none | one short probe request when the model is picked |

vLLM must be started with `--reasoning-parser` for the probe to see
reasoning, and what each level does is up to the model's chat template. The
model's reasoning text is not shown in the interface.

## Hosted OpenAI and Anthropic

Both have their own API and their own loop code (`hosted.go` in
[the agent loop](../harnessCore/README.md)).

- **OpenAI** uses the Responses API, because Chat Completions refuses tools
  together with reasoning effort from GPT-5.4 on. Nothing is stored at OpenAI
  (`store: false`).
- **Anthropic** uses the Messages API through Anthropic's Go SDK, streamed,
  with prompt caching on. Only the key saved by `/connect` is used; the
  `ANTHROPIC_*` environment variables are ignored.

Both return the model's reasoning sealed, and expect it back unchanged with
the next request. optine saves each reply as it came, next to the neutral
form every other provider gets, so reasoning survives `/resume`. After
`/model` moves to another provider, the replies are rebuilt from the neutral
form.

Claude's reasoning is tied to the exact conversation before it. Compaction, a
cleared tool result or a changed memory notebook alters that, so optine asks
Anthropic to drop the reasoning it outdates instead of refusing the request.

## Known limits

1. Ollama may silently cut a run's first request if it is longer than the
   window.
2. The OpenAI and Anthropic providers are tested against stand-in servers that
   enforce the APIs' rules, not yet on real models.
3. A GPT model newer than the table gets a 272,000-token window and the levels
   low, medium and high until it is added.
4. OpenAI replies are not streamed, so one that takes over 16 minutes fails.
5. The short notes Claude writes between tool calls are not always shown:
   newer models return the longer ones as hidden thinking.

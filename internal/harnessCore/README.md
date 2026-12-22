# The agent loop

[← back to the main README](../../README.md)

`internal/harnessCore` runs one of your messages against the model: it sends
the conversation, runs the tool calls that come back, sends their results,
and repeats until the model gives a final answer. It also keeps every request
inside the model's context window.

## One run

`AgentLoop` handles one message:

1. Snapshot the workspace (in Secure Mode, the staging dir) before the run,
   using the session's snapshot backend. See
   [snapshots](../harnessSnapshotter/README.md).
2. Rebuild the system prompt if its inputs changed (memory notebook, crawler
   availability, tool protocol).
3. Append your message, cut down first if it is over a quarter of the window
   (see below).
4. Run the native tool loop or the JSON envelope loop, depending on the
   model.
5. Save the history and take the after-snapshot, even when the run was
   interrupted.

Each loop calls the provider (Ollama's `/api/chat`, or the OpenAI-style
`/v1/chat/completions` of vLLM and OpenRouter, OpenAI's Responses API, or
Anthropic's Messages API), runs every tool call in the
reply through [dispatch and the policies](../harnessPermissions/README.md),
appends the results and calls again. A run starts with a budget of 10 model
calls; every round of tool calls adds one more, up to 55 per message, so a
run that keeps making progress can keep going but a stuck one cannot loop
forever.

## Native tool calling and the JSON envelope

Models with native tool calling get structured tool definitions and return
structured tool calls. Models without it get the
[JSON envelope protocol](../provider/README.md#native-tool-calling-and-the-json-envelope):
every reply is one JSON object, a `tool_call` or a `final_answer`, and the
provider is asked for JSON output. Both loops share the same tools,
policies, approvals, compaction and recovery.

## Interrupts

Press `esc` twice in the interface to interrupt a run. The run stops at the
next safe point: the HTTP request in flight is aborted, a running bash
command's process group is killed, and the remaining tool calls in that
reply are skipped. A pending approval is answered "no", so an interrupt never
runs a tool. The history keeps every completed turn, with a result for every
tool call, and records the interruption so the model knows on your next
message that the run did not finish.

## Recovery

- A malformed HTTP body, an invalid envelope or malformed tool arguments get
  a correction asking the model to send its last turn again. More than 5 in a
  row abort the run.
- A tool call that OpenAI or Anthropic cut off at the output limit is never
  run; the model is told to do the work in smaller calls.
- HTTP 429 is reported as a rate limit, and provider error text is shown
  (cut to 4 KB).
- A request the provider rejects as too long is shrunk and sent again (see
  below).

## Keeping requests inside the context window

Before each request optine estimates its size against the session's context
limit:

- At three quarters of the window it [compacts](../cli/README.md#compaction)
  mid-run, as often as it can. Once only your current message is left, it
  clears the run's older tool results instead, oldest first. Each cleared
  result is replaced by a note with the path of its full copy, which the
  model can read again.
- A request that would leave less than a tenth of the window for the reply is
  not sent, and the run ends saying so. A run's first request always goes
  out.
- If the provider still rejects a request as too long, the session is shrunk
  the same way and the request is sent again, up to 8 times per run.

## Large tool output

The results of one reply may together take a quarter of the window (about
6 KB on 8,192 tokens, 96 KB on 131,072). Smaller results pass as they are,
the rest share what is left, and nothing is lost:

- `read_file` stops at the last whole line that fits and tells the model the
  `start_line` to read on from.
- Other output is saved in full to
  `~/.config/optine/savedToolOutput/<session>/`, and the model gets its start
  and end plus the path. Reading there needs no approval; writing there still
  asks.
- `edit_file` and `write_file` results are never cut.

A message you send that is over a quarter of the window is handled the same
way, with a line on screen saying so. A `/rewind` to it puts the whole text
back in the prompt. The screen always shows results in full, and a `/rewind`
removes the output saved for the messages it takes back.

## Known limits

1. The model's own tool calls are never cleared to save context.
2. Saved tool output is only removed by `/rewind`.
3. Ollama may silently cut a run's first request if it is longer than the
   window.

# ADR-0015: Tools loop on the server and device tools run on the client

**Status:** Accepted · **Date:** 2026-06-07 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/tools.md`, `docs/design/plugins.md`, `server/conversations/tool_loop.go`, `server/conversations/elicit_broker.go`, `server/devicetools/`, `server/elicit/`, `server/mcpserver/`, the deleted `docs/device-tools-design.md` (at `198e9ad`) and commits `23a8607`, `9c8f063`, `a74f30a` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

A tool call is a round trip inside one turn: the model asks, something runs, the result
goes back, the model continues. The turn already lives on the server and survives a
client that disconnects
([ADR-0004](ADR-0004-stream-runs-are-durable-chunks-in-a-table.md)). A loop on the
client would die when iOS backgrounds the app. So the loop has run server-side since
commit `23a8607` (2026-05-02).

Two cases do not fit "the server runs it". The deleted `docs/device-tools-design.md`
states the first: EventKit, HealthKit and the user's notes folder "only exist on the
device. The server can't reach them; the device can't run a Go plugin." The second is a
secret. Commit `9c8f063` needed a tool to take an API key from the user "without the
value ever entering LLM context".

## Decision

1. The tool loop is `makeToolLoopSendFunc` in `server/conversations/tool_loop.go`. It
   wraps the driver's `Send` and runs inside the supervised stream run. The supervisor
   sees one chunk stream and one terminal `done`. `SendMessage` wraps only when the
   pipeline contributes a tool.
2. One round drains the upstream stream, dispatches each tool call, emits a
   `tool_result` chunk, appends the tool-use and tool-result messages to the request,
   and sends again. The loop stops at 8 rounds (`maxToolRounds`) with an error chunk.
3. Every tool comes from a plugin that implements `pluginapi.ToolProvider`
   ([ADR-0010](ADR-0010-plugins-are-compiled-in-go-with-opt-in-interfaces.md)). Dispatch
   is a name-to-plugin map built once per send. The first plugin to declare a name owns
   it.
4. Device tools run on the connected client. `Broker.Invoke` in
   `server/devicetools/broker.go` registers a pending call under a fresh UUID, emits a
   `device_tool_use` chunk, and blocks for up to 60 seconds. The client runs the call
   and posts the result to `/conversations/{id}/device-tools/{call_id}/respond`.
5. The device-tool catalog is Go, in `server/devicetools/catalog.go`. Read-only tools
   default on and mutating tools default off. `app_tools` serves Calendar, Reminders and
   Health from it. `files` has its own five-tool catalog and shares the broker.
6. Elicitation asks the user mid-call. A tool calls `Elicit` (types in
   `server/elicit/`), the broker in `server/conversations/elicit_broker.go` emits an
   `elicit` chunk and blocks for up to five minutes, and the client posts the answer to
   `/conversations/{id}/elicitations/{eid}/respond`. It works only on the in-process MCP
   transport served by `server/mcpserver/`.
7. An elicited value goes from the user to the server to the tool's return path. It is
   not written to message content and is not sent to the provider. Tools that take a
   secret (`create_user_model_provider`, `set_user_plugin_config`) elicit it.
8. Both respond endpoints are Bearer-authenticated, check ownership of the conversation,
   answer 404 for another user's conversation, and accept one response per call.

## Alternatives considered

- MCP on the device: the client hosts an MCP server and the existing `mcp` plugin gains
  a device transport. The design doc scores it at about a week for the first tool
  against about two days, and chooses the catalog and broker as the "pragmatic shape",
  with MCP-on-device "the right destination if device tools become a major surface
  area".
- Elicitation over the HTTP MCP transport. `server/elicit/elicit.go` defers it: it needs
  SSE response framing and a paired POST channel, and no concrete need has surfaced.
- A client-side loop. The sources record no point where it was weighed.

## Consequences

- A device tool needs a connected client. With none, the call times out at 60 seconds
  and the model reads a tool failure.
- Both brokers are in memory, which fits one process
  ([ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md)). A restart drops in-flight
  calls and a late response gets 404.
- Adding a device tool is a server release and a client release, because the catalog is
  server Go and the handler is client code.
- The model can be shown a device tool no connected client supports. The capability
  filter runs at execute time. `ToolsForClient` exists in `app_tools` and `files` and is
  not wired into the advertised tool list.
- A harness conversation gets none of this (ADR-0013).
- Tests hold the pieces: `server/devicetools/broker_test.go` (timeout,
  cross-conversation refusal), `server/conversations/elicit_broker_test.go` and
  `device_tools_handler_test.go`, and `cov_tool_loop_test.go` for the loop. Nothing
  enforces point 7 for a new tool: a tool that takes a secret as a plain argument
  compiles, and the secret lands in `tool_calls`.

## Reversal

Moving device tools to MCP-on-device is the reversal the design doc already describes:
port the catalog into client MCP handlers and point the `mcp` plugin at a device
transport. The loop and the chunk vocabulary stay. The evidence is the catalog growing
past what a hand-kept Go list and a client switch can carry. Moving the loop itself to
the client would undo ADR-0002 and ADR-0004 first. See [tools.md](../../design/tools.md)
for the mechanics.

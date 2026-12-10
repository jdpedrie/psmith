# ADR-0005: The API is ConnectRPC over h2c, and every RPC has its own request and response message

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/api/overview.md, docs/design/overview.md, docs/architecture.md and CLAUDE.md at commit ba402ee, proto/psmith/v1, buf.yaml, buf.gen.yaml and cmd/psmithd/main.go by an agent, from decisions already in force. The owner has not yet read this record.

## Context

The server streams tokens to an iOS app and a Mac app
([ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)). We
need generated clients in Go and Swift, server streaming that a browser can
consume without a proxy in front, and a schema that can grow without
breaking a client that shipped last month.

## Decision

1. The schema in `proto/psmith/v1/` is the source of truth: 13 files, 12
   services and 112 RPCs today. Prose docs describe it. They do not define
   it.
2. `psmithd` serves the Connect protocol over cleartext HTTP/2 through
   `h2c.NewHandler` in `cmd/psmithd/main.go`. TLS belongs to a proxy in
   front.
3. `make proto` runs `buf generate`. Go stubs land in `gen/psmith/v1`, Swift
   stubs in `clients/PsmithSwift/Sources/PsmithKit/Generated`. Both are
   checked in and never edited by hand. The `connectrpc/go` plugin is pinned
   in `buf.gen.yaml` to the `connectrpc.com/connect` version in `go.mod`
   (v1.19.2).
4. Model output reaches a client only through a streaming RPC,
   `StreamsService.SubscribeStream`. `SendMessage` and `Compact` are unary
   and return a `StreamRun` to subscribe to. `docs/architecture.md` at
   `ba402ee`: "Treat ConnectRPC streaming as the default for any
   LLM-output-bearing endpoint."
5. Every RPC `Foo` takes `FooRequest` and returns `FooResponse`. No RPC
   returns a domain message such as `Conversation` or `Profile`. No RPC
   returns `google.protobuf.Empty`. `CLAUDE.md` at `ba402ee`: "Even no-data
   responses use `message FooResponse {}`."
6. One RPC breaks point 5 today. `EventsService.SubscribeAccountEvents`
   returns `stream AccountEvent`, and has since commit `e747fd9`
   (2026-05-18). The other 111 conform.
7. A few plain HTTP endpoints sit beside the RPCs (file download, the
   device-tool and elicitation responses, health). They use the same bearer
   token. See [non-rpc-endpoints.md](../../api/non-rpc-endpoints.md).

## Alternatives considered

- gRPC with a gRPC-Web proxy for browsers. The sources do not name it, but
  [overview.md](../../design/overview.md) gives "browser support without a
  gRPC-Web proxy" as a reason for Connect, next to first-class Go and Swift
  codegen and clean server streaming.
- Returning domain messages or `Empty`. Rejected in the first commit's
  `CLAUDE.md` for wire compatibility: a dedicated response can gain a field
  later without a schema break.
- A streaming `SendMessage`. Rejected so a run's lifetime is not tied to one
  connection ([the API overview](../../api/overview.md)).

## Consequences

- Adding a field to any response is safe. Adding an RPC costs two messages
  even when both are empty.
- A client is generated, not written.
- Forbidden: a hand edit under `gen/` or `Generated/`, a bare domain
  message or `Empty` as a response, and a unary RPC that returns model
  output.
- `buf lint` at level STANDARD holds point 5 through its request and
  response naming rules. `make lint` runs it from `scripts/stack/lint.sh`.
  The gate is red today: `buf lint` reports the `AccountEvent` response and
  the unprefixed values of an enum in `profiles.proto`.
- `buf.yaml` configures breaking-change detection at FILE level. No Make
  target runs `buf breaking`, so nothing enforces it.
- The rule is written in the "Conventions" section of the pre-guardrails
  `CLAUDE.md`. The new `AGENTS.md` does not carry it yet.

## Reversal

Changing transport means regenerating both clients, rewriting every handler
signature and replacing the stream subscriber in PsmithKit. Evidence that
would justify it: a client platform we need has no Connect runtime.
Relaxing point 5 needs no migration, since it only stops adding messages,
but every RPC that then returns a shared message loses the room to grow.
Fixing point 6 is a wire change for every shipped client: a
`SubscribeAccountEventsResponse` that wraps `AccountEvent`.

# ADR-0018: The web client is server-rendered inside psmithd

**Status:** Accepted · **Date:** 2026-06-15 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/clients/web.md`, `docs/clients/web-redesign/plan.md`, `server/web/`, `cmd/psmithd/main.go`, the `web-generate` target in `Makefile`, and commits `06ee626` and `3846c13` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

We wanted a browser client without giving up the two things the project
optimizes for: one Go binary, and streams the server owns (see
[ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md) and
[ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)).
A browser app built on the RPC API would add a Node toolchain, a second
deploy and a TypeScript client to keep in step with the protos. It would also
hit a wall: browsers can't do Connect client streaming, so `UploadFile` does
not work from a page. [web.md](../../clients/web.md) states the trade under
"Why server-rendered".

## Decision

1. The web client is a Go package, `server/web`, mounted on psmithd's own mux
   by `web.New` in `cmd/psmithd/main.go`. It is not a separate process and it
   is not deployed separately.
2. It calls the services in process: conversations, profiles, model
   providers, files, the stream supervisor and the event bus, handed in
   through `web.Deps`. It does not go through ConnectRPC.
3. HTML is [templ](https://templ.guide). Every page works as plain HTML: forms
   post and links navigate. [htmx](https://htmx.org) and its SSE extension
   swap fragments and stream replies. There is no client-side framework and
   no bundler.
4. Assets are vendored under `server/web/assets/` (`htmx.min.js`, `sse.js`,
   the fonts) and compiled into the binary with `go:embed`.
5. The generated `*_templ.go` files are committed. `make web-generate` runs
   templ at the version pinned as `TEMPL_VERSION` in the `Makefile`. A plain
   `go build ./...` needs no extra step.
6. Sign-in is a cookie that points at the same `sessions` table the bearer
   token uses (see
   [ADR-0016](ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md)).
7. Parity means the same features and behavior as the apps, backed by the
   same services. The [client spec](../../clients/client-spec.md) is the
   checklist. The pages follow the "Psmith web design" canvas recorded in
   [web-redesign/plan.md](../../clients/web-redesign/plan.md).

## Alternatives considered

- A separate web app over the RPC API. Rejected in `web.md`: "no Node runtime,
  no second deploy, no TypeScript client to keep in sync, and direct
  in-process access to the streaming supervisor."
- Datastar for the interactive layer. This shipped first (commit `06ee626`,
  2026-06-15) and was replaced by htmx the same day (commit `3846c13`). The
  commit message gives the reason: Datastar's event, action and SSE plugins
  "never attached its listeners in the browser", so the composer's submit
  never fired and a send did a full page navigation.
- Generating templ output at build time and keeping it out of git. The
  sources don't discuss it. The stated benefit of committing is in `web.md`:
  "`go build ./...` and `make build` need no extra step."

## Consequences

- One binary serves the API and the browser UI. An operator who runs psmithd
  has the web client.
- A handler in `server/web` has the supervisor in hand. A reply streams as
  named SSE events with no second hop.
- The web client does not exercise the wire contract the way iOS and Mac do.
  A bug in an RPC handler can pass the web tests. `web.md` names this as the
  trade.
- Logic that lives in PsmithKit has to be ported to Go for the web, and the
  two copies have to say the same thing. `server/costforecast/warning.go` is
  a port of PsmithKit's `CostWarning`, and its tests assert the same strings
  the Swift tests assert.
- Device tools don't run in a browser. That is the one standing parity gap
  (commit `06ee626`).
- Editing a `.templ` file without running `make web-generate` leaves stale
  generated code in the tree. Nothing enforces this. No CI step regenerates
  and diffs.
- A JavaScript build step, an npm dependency or a SPA framework in
  `server/web` is forbidden by this record. Nothing enforces that either.

## Reversal

A separate web app would need a browser-safe upload path, a generated
TypeScript client, a build pipeline and a second thing to deploy. What would
justify it is a requirement the server-rendered pages can't meet: offline
use, or interaction that outgrows fragment swaps. The 25 templ files and
their handlers would be rewritten, not ported.

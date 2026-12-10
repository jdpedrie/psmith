# ADR-0006: Each driver talks to its vendor directly behind our own provider interface, with no multi-provider framework

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from docs/design/providers.md, docs/design/overview.md, docs/architecture.md at commit ba402ee, server/providers, go.mod and commit b6f9e35 by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Psmith puts Anthropic, OpenAI, Google and any OpenAI-shaped endpoint behind
one chat surface, and the point of the product is the knobs other chat UIs
hide. Those knobs are vendor-specific: Anthropic `cache_control` and signed
thinking blocks, the OpenAI Responses API, Gemini safety settings and
`cachedContents`. A layer that flattens providers to a common shape removes
exactly what we want to expose.

## Decision

1. The common shape is ours. `server/providers/providers.go` defines
   `Provider` (`Type`, `Stateful`, `DiscoverModels`, `RenderThinkingToText`),
   `StatelessProvider` (`Send`) and `StatefulProvider` (`StartSession`,
   `SendInSession`, `TerminateSession`). Optional interfaces are
   `TokenCounter`, and `ExplicitCacheProvider` and `FileUploader` in
   `server/providers/cache.go`.
2. A driver is one subpackage that registers a type string in `init()`.
   `Register` panics on a duplicate. Five ship today:

   | Type | Package | Talks through |
   |---|---|---|
   | `anthropic` | `server/providers/anthropic` | `anthropic-sdk-go` |
   | `openai-compatible` | `server/providers/openai` | `openai-go`, with a custom base URL for other endpoints |
   | `google` | `server/providers/google` | `net/http` against the Gemini REST API |
   | `claude-code-subprocess` | `server/providers/claudecode` | our own `claudesdk` |
   | `codex-app-server` | `server/providers/codex` | our own `codexsdk` |

3. `go.mod` carries no multi-provider framework.
4. Vendor-specific settings are typed fields on `CallSettings`:
   `AnthropicExtras`, `OpenAIExtras`, `GoogleExtras`. A driver reads its own
   and ignores the rest.
5. Every driver emits the one chunk vocabulary (`providers.Chunk`). Nothing
   above the driver sees a vendor's stream shape.
6. Provider configuration has three layers
   ([providers.md](../../design/providers.md)). A driver is compiled code.
   A provider instance is a `user_model_providers` row (type, label,
   credentials). An enabled model is a `user_models` row under an instance.
   A user can hold several instances of one driver type.
7. Code outside a driver opens one through `server/providerkit`, which
   loads the row, checks the owner, decrypts the config and calls
   `providers.Build`.

## Alternatives considered

- LangChainGo, Eino and Genkit-Go. `docs/architecture.md` at `ba402ee` says
  all three "either flatten provider-specific features" or "impose a
  conversation-memory model that would fight Clark's message tree". Clark
  was the project's first name. The same passage says the common interface
  over providers "is Clark's own Go interface, not a framework's."
- `sashabaranov/go-openai`. Dropped for the official `openai-go`, which the
  same document calls fresher and feature-complete.
- `go-genai` for Gemini. The first commit planned it. The driver shipped
  three days later (commit `b6f9e35`, 2026-04-30) on plain HTTP, and its
  package comment says the REST surface is small enough that an SDK is not
  worth vendoring.
- Community SDKs for Claude Code and Codex. The first commit says to read
  them, not depend on them: the CLI surface is unstable upstream.

## Consequences

- A vendor feature is ours the day its API ships it. We write the code.
- Adding a backend is a Go package and a recompile. The
  `/psmith-add-provider` skill scaffolds it, and its tests run the real
  parsing path against `fakellm`.
- Cross-provider behavior is our job: thinking rendered to text for another
  vendor, tool history translated on the way out.
- Forbidden: a provider framework between a driver and its vendor, a vendor
  type in a signature outside its driver package, and a call to
  `providers.Build` that skips `server/providerkit` for a user's row.
- Nothing enforces this beyond the duplicate-registration panic.
- Model metadata snapshots are
  [ADR-0012](ADR-0012-model-metadata-is-a-live-catalog-and-a-per-user-snapshot.md),
  credential encryption is
  [ADR-0011](ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md),
  stateful drivers are
  [ADR-0013](ADR-0013-a-harness-conversation-is-bound-to-its-provider.md).

## Reversal

Adopting a framework means rewriting five drivers and re-deriving every
vendor-specific setting through whatever the framework exposes. Evidence
that would justify it: a framework that passes cache control, signed
thinking, Responses and safety settings through untouched and does not
impose its own conversation memory.

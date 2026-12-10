# Psmith documentation

Psmith is a self-hosted AI chat orchestrator: one Go server owns every conversation and provider credential, and thin clients render state and stream output without losing work when they disconnect. The iOS app is the reference client.

Start with [design/overview.md](design/overview.md). It explains what Psmith is, what it optimizes for, and how a turn flows end to end, then points into the rest.

This tree is the authoritative documentation. The older single-file planning and design notes (`architecture.md`, `ios-plan.md`, `ios-screens.md`, `harness-plan.md`, `multimodal-plan.md`, `conformance.md`, `device-tools-design.md`) have been removed; their content lives here now, reorganized by subsystem.

## How we work

The rules, the plan and the decisions. An agent reads these before the
design. `make docs-check` fails on a document this page does not reach.

Guardrails, the rules every session follows:

- [guardrails/standing-rules.md](guardrails/standing-rules.md): the owner's rules for every agent. Production, git, secrets, spend, the owner's machine, design, writing.
- [guardrails/ai-development-workflow.md](guardrails/ai-development-workflow.md): the five-stage loop, subagents, background work, when to stop and ask.
- [guardrails/tdd-policy.md](guardrails/tdd-policy.md): test first, per layer. The gates, impacted-test runs, coverage.
- [guardrails/documentation-policy.md](guardrails/documentation-policy.md): the tiers, the rules, what not to document.
- [guardrails/definition-of-done.md](guardrails/definition-of-done.md): the checklist a report is ticked against.
- [guardrails/review-checklist.md](guardrails/review-checklist.md): spec compliance, then code quality.
- [guardrails/enforcement.md](guardrails/enforcement.md): which check holds which rule.
- [guardrails/operations-are-jobs.md](guardrails/operations-are-jobs.md): why a repeatable operation is a job in the server, not a command.

`guardrails/coverage-critical.txt` lists the code held at 100% coverage.

Architecture:

- [architecture/README.md](architecture/README.md): the specification. What Psmith is for and the invariants it keeps.
- [architecture/decisions/README.md](architecture/decisions/README.md): the decision records, in order.

Plan:

- [plan/README.md](plan/README.md): the status table. What is done, in progress, held or paused.
- [plan/project-brief.md](plan/project-brief.md): what the owner said the project is, and the gaps still to ask.
- [plan/open-decisions.md](plan/open-decisions.md): every undecided question, with the default work proceeds under.
- [plan/planner-decisions.md](plan/planner-decisions.md): what an agent decided on the owner's behalf.
- [plan/interfaces.md](plan/interfaces.md): the names more than one part of the system depends on.
- [plan/workstreams/README.md](plan/workstreams/README.md): how a workstream plan is written.
- [todo.md](todo.md): the tactical backlog.

Development and operations:

- [development/README.md](development/README.md): the Make contract, the stack scripts, the checkers.
- [runbooks/README.md](runbooks/README.md): one page per procedure. [runbooks/production-release.md](runbooks/production-release.md) is how a change reaches `master` and the owner's deployment.

## Design

How the system works, one subsystem per document.

- [design/overview.md](design/overview.md) — what Psmith is, goals, topology, stack, the shape of a turn.
- [design/data-model.md](design/data-model.md) — conversation, context, the message tree, roles, profiles, inheritance, editing, branching.
- [profiles/README.md](profiles/README.md) — importable `.psmithprofile` bundles, and how to regenerate them.
- [design/profile-sharing.md](design/profile-sharing.md) — exporting a profile as a portable bundle and importing it into another account: what never travels, how per-user references are rewritten as portable handles, flatten versus preserve.
- [design/providers.md](design/providers.md) — drivers, provider instances, enabled models, the live catalog, stateless vs stateful, per-driver behavior.
- [design/provider-sign-in.md](design/provider-sign-in.md): connecting OpenRouter and ChatGPT by signing in, token refresh, what plan usage restricts.
- [design/history-builder.md](design/history-builder.md) — building the wire prefix: walking the tree, role mapping, thinking, tool history, attachments, plugin contributions.
- [design/expiring-blocks.md](design/expiring-blocks.md): spans of a message that are sent for a few turns and then dropped from the wire, who declares them, and why stripping waits for a cheap moment.
- [design/streaming.md](design/streaming.md) — the stream supervisor, durable chunks, the broker, retry, subscribe and replay, the chunk vocabulary.
- [design/plugins.md](design/plugins.md) — the plugin code layout (`pluginapi`, `pluginapi/host`, `plugins/<name>/`), the interface set, the pipeline and its inheritance, where each capability runs, the shipped catalog.
- [design/game-master.md](design/game-master.md) — the game-master plugin: why the engine owns every number, how 3d6 and outcome bands work, clocks and off-menu actions, and how branch-scoped state makes forking a conversation fork the campaign.
- [design/council.md](design/council.md) — council mode: several persona profiles answering one question and arguing it out, an invisible moderator routing turns, why alternation forces interstitial directions, what it costs in cache, and how personas stay visually distinct without breaking themes.
- [design/tools.md](design/tools.md) — the tool loop, server tools, device tools, the brokers, elicitation.
- [design/compression.md](design/compression.md) — two-stage compaction and the context lifecycle.
- [design/embeddings-and-search.md](design/embeddings-and-search.md) — embedder config, the background worker, semantic history search, the memory plugin.
- [design/auth-and-users.md](design/auth-and-users.md) — sessions, the interceptor, bootstrap, admin, ownership, the events bus.
- [design/encryption.md](design/encryption.md) — at-rest encryption, the master key, the file-URL sub-key, threat tiers.
- [design/titles-cost-observability.md](design/titles-cost-observability.md) — auto-titles, the cost ledger, Langfuse tracing.
- [design/speech.md](design/speech.md) — text-to-speech: the sentence-chunked synthesis paradigm, the driver interface, the /tts endpoint, on-device default. v1 shipped (server + iOS); Mac/web UI deferred.

- [server-assessment.md](server-assessment.md) — architecture review of `server/`: duplication, structural debt, and the things that bite as concurrency rises. Snapshot, not a design doc.

## API

The wire contract.

- [api/overview.md](api/overview.md) — conventions, auth, error codes, sparse updates, streaming, the enums, the service list.
- [api/services.md](api/services.md) — per-service RPC reference for all ten ConnectRPC services.
- [api/non-rpc-endpoints.md](api/non-rpc-endpoints.md) — `/files/{id}`, `/mcp`, `/healthz`, and the device-tool and elicitation respond endpoints.

## Schema

- [schema/database.md](schema/database.md) — the full current Postgres schema, the migration history, and the special features.

## Operations

Running it.

- [operations/installation.md](operations/installation.md) — the three ways to run Psmith (Docker Compose, Docker, from source), the encryption key, the first user, and migrations.
- [operations/configuration.md](operations/configuration.md) — every environment variable.
- [operations/building-and-codegen.md](operations/building-and-codegen.md) — building, buf and sqlc codegen, the test layers, the fake LLM.
- [operations/fakellm.md](operations/fakellm.md) — the fake-LLM test harness: flavors, the script model, the server API, gotchas.

## Clients

- [clients/client-spec.md](clients/client-spec.md) — the provider-agnostic contract any client must honor: auth, the RPC flows, streaming and reconnection, offline behavior, device tools, elicitation, file upload, ordering and idempotency.
- [clients/ios-reference.md](clients/ios-reference.md) — the iOS reference implementation: PsmithKit and PsmithUI layering, the stream hub, repositories, view models, account switching, the offline queue, the cache, device-tool dispatch, the screens.
- [clients/building-ios.md](clients/building-ios.md) — building and running the iOS app: prerequisites, the simulator loop, the make targets, running on a physical device, signing, troubleshooting.
- [clients/chat-scroll.md](clients/chat-scroll.md) — the chat transcript's scroll architecture: the estimate-error physics behind every historical scroll bug, the follow/park/backfill state machine, the width containment strategy, and the mid-stream repro harness.
- [clients/mac-settings/inventory-app-panes.md](clients/mac-settings/inventory-app-panes.md) and [inventory-data-panes.md](clients/mac-settings/inventory-data-panes.md) — every screen, field, action and modal in the Mac Settings window before the no-modal redesign: General, Appearance, Usage, Integrations, the account menu, then Models, Profiles, Plugins and Servers. A snapshot for the rebuild, not a spec.
- [clients/mac-main/inventory-shell.md](clients/mac-main/inventory-shell.md) and [inventory-conversation.md](clients/mac-main/inventory-conversation.md) — every screen, state, control and modal in the Mac main window before the no-modal redesign: window, list, account menu, sign-in, drafts, then the transcript, composer, compression, inspector and every sheet. A snapshot for the rebuild, not a spec.
- [clients/web.md](clients/web.md) — the server-rendered web client: templ + htmx (with the SSE extension), in-process service calls, cookie sessions, SSE streaming. Early but functional.

## Project notes

- [testing-plan.md](testing-plan.md) — the Swift two-layer test harness plan.
- [todo.md](todo.md) — tactical deferred work from in-flight implementation.

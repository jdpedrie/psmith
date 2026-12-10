# Open Decisions Register

Every question that is not settled, and every one that was. Each row has a
**recommended default** so that work can proceed under a stated assumption;
the **gate** is what must happen before the default becomes final. A decision
that is resolved has an ADR, or a dated line in its row saying who resolved
it and how. Nothing here blocks work unless the "Blocks" column says so.

How to keep it
([the decision-records skill](../../.agents/skills/decision-records/SKILL.md)
has the detail):

- **A row is added the moment a question is noticed**, not when it becomes
  urgent. Numbers are never reused; `make docs-check` fails on a duplicate.
- **A plan that relies on a default says so** in its Global Constraints, by
  row number, so that when the decision lands the plans to revisit can be
  found by searching for it.
- **A resolved row is amended, not deleted.** Lead the default column with
  the resolution in bold: `**Resolved by <who> YYYY-MM-DD: <what>.**` and
  the ADR. A later change leads with `**Superseded YYYY-MM-DD by ...**` and
  keeps what it replaced, so the row is the history of the question.
- **Quote the owner when the decision is theirs.** A default an agent picked
  is not the owner's choice
  ([planner decisions](planner-decisions.md) is where those are listed).

Rows 1 to 8 were opened or resolved on 2026-12-09, when the repository
adopted this system. Rows 9 onward are questions that work had already left
open: most came out of the expiring-blocks work and the coverage pass of the
same week. The long descriptions are in [the backlog](../todo.md) and are not
repeated here.

| # | Decision | Options | Recommended default (assumption in plan) | Gate / evidence | Blocks |
|---|---|---|---|---|---|
| 1 | Language, framework and stores | Decided long before this register existed | **Resolved before adoption, recorded 2026-12-09:** Go, Postgres with pgvector, ConnectRPC, vendor SDKs, SwiftUI clients. [ADR-0003](../architecture/decisions/ADR-0003-one-go-binary-and-one-postgres.md), [ADR-0005](../architecture/decisions/ADR-0005-connectrpc-with-a-message-pair-per-rpc.md), [ADR-0006](../architecture/decisions/ADR-0006-vendor-sdks-behind-our-own-provider-interface.md), [ADR-0007](../architecture/decisions/ADR-0007-postgres-through-pgx-and-sqlc-with-goose-migrations.md). The records are reconstructions the owner has not read | The owner reads the records | Nothing |
| 2 | Where it runs, and how a change reaches the owner's deployment | Docker Compose; a single container; from source | **Resolved by the owner 2026-12-09: "docker via coolify, exposed to devices via tailnet".** The owner added the same day: "coolify deploys on my action, not on every push" ([the release runbook](../runbooks/production-release.md)). Before that the default was Docker Compose, an agent's assumption | None | Nothing |
| 3 | The spend threshold that needs approval | About $5, or another figure | **Resolved by the owner 2026-12-09: "any real money spend must be approved for this project".** There is no threshold ([standing rules](../guardrails/standing-rules.md#spend)). Before that the default was the template's "about $5" | None | Nothing |
| 4 | Hosted CI | GitHub Actions for Go only; for everything (macOS runners for Swift); none | **Resolved by the owner 2026-12-09: "no ci for now".** `make ci` on this machine is the gate | Reopen when a second contributor appears or a regression reaches `master` that `make ci` would have caught | Nothing |
| 5 | Commit message style | The existing style (one lowercase line naming what changed); Conventional Commits, as the template's rules assume | **Resolved by the owner 2026-12-09: "switch".** Conventional Commits, one task per commit ([standing rules](../guardrails/standing-rules.md#git)). The 518 commits before it keep their style. Before that the default was the existing style | None | Nothing |
| 6 | Race detection and shuffled order in `make test` | On, as the template's contract asks; off, as the suite has always run | **Off.** The suite has never run with either, and the web package alone takes 220 seconds. An agent's call ([planner decisions, row 5](planner-decisions.md)) | Run the suite once with `-race -shuffle=on`, fix what it finds, then turn them on | Nothing |
| 7 | Milestones | Name a demonstrable state to work toward; keep working from the backlog's priority order | **Resolved by the owner 2026-12-09: there are none.** "it's mostly complete, just odds and ends, bug fixes, occasional new features whn i think of stuff i want." | None | Nothing |
| 8 | Installing the pre-commit hooks | The owner runs `make setup`; leave them off | **Left off.** `pre-commit` is not installed on this machine and agents do not install things. Until then `make ci` is the only gate | The owner installs `pre-commit` and runs `make setup` | Nothing |
| 9 | Test-first | The template's rule; psmith's earlier rule (complete coverage, written with the code) | **Resolved by the owner 2026-12-09: "adopt test first".** [TDD policy](../guardrails/tdd-policy.md) | None | Nothing |
| 10 | The owner's global preferences in this repository | Commit them to the standing rules; keep them private | **Resolved by the owner 2026-12-09: "yes".** [Standing rules](../guardrails/standing-rules.md) | None | Nothing |
| 11 | `get_user_plugin_settings` returns stored secrets to the model | Redact fields marked `Global` or `Secret`; add a separate secret marker; return nothing but which keys are set | **Redact every field the plugin marks `Global` or `Secret`**, as profile export already does. Not built: it is a contract change | The owner picks | Nothing, but it is a secret reaching a model today |
| 12 | Whether OpenAI's prompt cache follows a mid-prefix change | Longest-prefix in 128-token steps, as documented; ends-of-request only, as one run measured | **Unmeasured.** OpenAI gets the plain cost comparison and no free tail. The one run was on a provider that was timing out ([expiring-blocks.md](../design/expiring-blocks.md)) | A clean probe run on both shapes, with a cold turn | Nothing |
| 13 | The size of Gemini's free tail | 2,000 tokens (one cache step); larger | **2,000**, measured free. A change about 1,750 tokens back was also free, so the real limit may be higher | A probe run with the change 4,000 and 8,000 tokens back | Nothing |
| 14 | The 20-turn horizon in the strip rule | A constant; a setting; derived from the conversation's length | **A constant**, `costforecast.StripHorizonTurns`. At current prices the branch it feeds never fires on Anthropic | Evidence that a real conversation waits when it should strip | Nothing |
| 15 | The embeddings worker and the `expiring_blocks` switch | Give the worker the conversation's rules; keep reading the tag as written | **Reads the tag as written**, whatever the profile says. A hidden block that relies on the plugin's default is indexed | A decision on how the worker learns a conversation's pipeline | Nothing |
| 16 | A second cache marker on the Anthropic system prompt | Add it; leave one marker | **One marker.** Any mid-prefix change on a chain past about 20 blocks loses the cached system prompt too. Measured, not fixed | A probe run with the second marker | Nothing |
| 17 | Concurrent sends on one conversation | Serialise them (the test's expectation); refuse the second (what `requireNoActiveStream` does) | **Refuse the second**, which is what the code does. `TestMultiTurn_ConcurrentSendsSerialize` expects the other and fails 2 runs in 30 | The owner picks the contract; the test or the code follows | Nothing |
| 18 | Caller mistakes that return `Internal` | Fix each to its proper code; leave them | **Fix them**, one at a time with a failing test first. Eight are listed in [the backlog](../todo.md) | None needed; they are plain bugs. Listed here because a client may depend on the current code | Nothing |
| 19 | `UpdateProfile` and `UpdateUserModel` are not atomic | Wrap each in a transaction; validate before the first write | **Wrap each in a transaction.** Not built | None needed | Nothing |
| 20 | A failed tool call's stored shape | Keep `"output": null` beside `error`; store exactly one | **Keep it**, because clients read it today. The proto says exactly one is set | A check of what each client does with it | Nothing |
| 21 | The identifier `allowlist` in `server/auth/interceptor.go` | Rename to `whitelist`, per the standing rule; leave existing code | **Leave it** until the owner says. The rule says to match what the owner wrote, and who wrote this is not recorded | The owner says | Nothing |
| 22 | The 11 bare work markers | Resolve each; attribute each to a register row or the backlog | **Attribute each**: most say "Layer 3 (XCUITest)", which is a deferred test layer with no row yet. Until then `make no-todo` fails | Row 23 | `make ci` |
| 23 | A third Swift test layer (XCUITest) | Build it; rule it out | **Not built.** The standing rule against driving the owner's screen rules out running it on this machine while they work | The owner says | Nothing |
| 24 | Dynamic plugins | Activate by config with hot-swap; stay compiled-in | **Stay compiled-in** ([ADR-0010](../architecture/decisions/ADR-0010-plugins-are-compiled-in-go-with-opt-in-interfaces.md)). Surveyed 2026-07-28 and parked | A use MCP does not already serve | Nothing |
| 25 | Sharing between users | `visibility` on providers; stay per-user | **Stay per-user** ([ADR-0016](../architecture/decisions/ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md)) | A second user exists | Nothing |
| 26 | Per-user encryption keys (Tier B) | Keys derived from the password; stay on one master key | **One master key** ([ADR-0011](../architecture/decisions/ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md)) | A second user, or a threat the master key does not cover | Nothing |
| 27 | `make lint` fails on `buf lint` | Rename `AccountEvent` to a response message and prefix the `ConfigFieldType` enum values (both break the wire); add narrow exceptions to `buf.yaml`; leave it red | **Add narrow exceptions**, each with its reason beside it. Renaming breaks every client build at once for no gain. Not done: changing a gate is its own reviewed commit ([enforcement](../guardrails/enforcement.md#when-a-gate-is-in-the-way)) | The owner picks | `make ci` |
| 28 | With no `PSMITH_MASTER_KEY`, the key that signs file URLs is a constant anyone can compute | Refuse to start without a master key; generate and persist a random signing key; leave it and warn | **Generate and persist a random signing key** when there is no master key. Not built. Found 2026-12-09 while reconstructing [ADR-0011](../architecture/decisions/ADR-0011-message-bodies-are-plaintext-and-credentials-are-encrypted.md) | The owner picks | Nothing |
| 29 | `welcome_message` is not inherited from a parent profile, though migration 00030 and `data-model.md` say it is | Merge it in `mergeFromParent`; document that it does not inherit | **Merge it.** It reads as a bug. Not fixed | A failing test first | Nothing |
| 30 | A deleted or renamed system profile comes back at the next login | Stop reseeding once seeded, as the code comment claims; keep reseeding | **Stop reseeding once seeded.** Read from the code, not tested either way | A test that deletes one and logs in again | Nothing |
| 31 | `buf breaking` is configured and nothing runs it | Add it to `make lint` against `master`; drop the config | **Add it to `make lint`.** Not done | None needed | Nothing |
| 32 | No check regenerates `gen/`, `server/store/` or the templ output and compares | Add a regenerate-and-diff step to `make ci`; rely on review | **Add the step.** It is what would hold AGENTS.md rule 15. Not done | None needed | Nothing |
| 33 | Decisions in force with no record yet | Write a record for each; leave them in the design documents | **Write them as they are next touched.** The list is in [the decision index](../architecture/decisions/README.md#in-force-with-no-record-yet) | None needed | Nothing |
| 34 | Design documents that are stale against the code | Fix them in one pass; fix each when its subsystem is next touched | **One pass**, as its own line of work. 30 places are listed in [the backlog](../todo.md) | None needed | Nothing |
| 35 | Model price refresh: which models count as "active" for the price-change note | Every enabled model; only models used in the last 30 days; only models a profile or conversation defaults to | **RESOLVED 2026-12-10: Every enabled model** ([ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)). The owner accepted the default ("Yes, build it") | Done | Nothing |
| 36 | Model price refresh: what a refresh does to a price the user edited by hand on a catalog model | Overwrite it with the catalog's; leave any row whose price was edited (needs a marker column, since `metadata_source` stays `catalog` after an edit); never refresh prices on an edited row but still report the catalog's change | **RESOLVED 2026-12-10: Leave an edited row alone** ([ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)). The owner accepted the default ("Yes, build it") | Done | Nothing |
| 37 | Model price refresh: how often the job runs | Every 12 hours, with the catalog's own max age; daily; a config value | **RESOLVED 2026-12-10: Every 12 hours** ([ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)). The owner accepted the default ("Yes, build it") | Done | Nothing |
| 38 | Model price refresh: where the note shows and how long it lives | The chats list on iOS, the conversation list on the Mac and the web client's home, until dismissed; iOS only; also a line on the model's Settings page | **RESOLVED 2026-12-10: All three clients, until dismissed** ([ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)). The owner accepted the default ("Yes, build it") | Done | Nothing |

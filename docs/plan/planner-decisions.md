# Decisions Made by the Planner, for the Owner's Review

Every decision an agent made on the owner's behalf while planning or
building: a library picked, a pattern adopted, a default assumed where
nobody was asked. Each row says what was chosen, why, and what changes if
the choice is reversed. The owner reviews this page instead of discovering
the choices in the code.

Rows marked **strong** are ones the agent would argue for; **default** means
either choice is fine and this one was picked to keep moving. When the owner
confirms or overturns a row, say so in the row with the date, and move a
confirmed strong choice into an ADR. Superseded rows stay as an audit trail,
marked resolved or reopened.

This page is what keeps attribution honest: a choice listed here is the
agent's, and is never described elsewhere as the owner's.

Rows 2 to 9 were written on 2026-12-09, when the repository adopted this
system. They cover what agents chose that week. Choices agents made earlier
are not reconstructed here: they are in the code and the design documents,
unlabelled.

| # | Area | Chosen | Why | If reversed | Lives in |
|---|---|---|---|---|---|
| 1 | Process | The guardrails in `docs/guardrails/`, as shipped by the template (**strong**). **Confirmed in outline by the owner 2026-12-09** ("sounds right, go", and "adopt test first"). They have not read the documents | They are the system the template was extracted from | Edit or delete the guardrail and its check in one commit ([ADR-0001](../architecture/decisions/ADR-0001-agents-build-under-checked-guardrails.md)) | `AGENTS.md`, `docs/guardrails/` |
| 2 | Docs layout | The existing tree stays. `docs/design/`, `api/`, `schema/`, `clients/` and `operations/` are the component tier. The template's `architecture/`, `plan/`, `guardrails/`, `development/` and `runbooks/` sit beside them (**strong**). **Confirmed by the owner 2026-12-09** ("sounds right") | Moving 50 files to the template's layout breaks every link and buys nothing | Move the files and fix the links; `make docs-check` finds every break | `docs/` |
| 3 | Checker config | `component_roots` and `package_docs` are empty, so the checker does not require a `docs/<directory>/README.md` per code directory or a `doc.go` per package (**default**) | Psmith's component documents are organised by subsystem, not by directory. Turning the check on would demand some 40 new files | Fill in `tools/repocheck/config.json` and write the documents it asks for | `tools/repocheck/config.json` |
| 4 | Decision records | 21 records reconstructed from the design documents, the code and git history, each marked as a reconstruction the owner has not read (**strong**) | A decision that is not written down is made again, differently. The marking keeps an agent's reading from passing as the owner's words | Delete or rewrite any record the owner says is wrong | `docs/architecture/decisions/` |
| 5 | Test contract | `make test` runs `go test ./... -count=1`, without the race detector or shuffled order the template's contract asks for (**default**) | The suite has never run with either, and turning them on blind would redden a gate another session was using. [Decision 6](open-decisions.md) | Add the flags in `scripts/stack/test.sh` and fix what they find | `scripts/stack/test.sh` |
| 6 | Coverage gate | Six entries held at 100%: the auth interceptor, `crypto.Secret`, `server/costforecast`, `server/history`, `pluginapi/expiring.go`, `server/pagetoken` (**default**). **Confirmed by the owner 2026-12-09** ("5 agree") | Each is somewhere a wrong answer is silent, and each was already at 100% after the coverage pass. The pass found a real leak in `crypto.Secret` | Edit `docs/guardrails/coverage-critical.txt` in a reviewed commit | `docs/guardrails/coverage-critical.txt` |
| 7 | Expiring blocks | The 20-turn payback horizon, Gemini's 2,000-token free tail, the plain comparison for OpenAI, and the whole cached prefix as Anthropic's cost side (**default**, measured where noted) | The owner decided the shape (lazy stripping by cache kind, behind a plugin that writes no prompt). These numbers are what an agent picked to make it run. [Decisions 12 to 16](open-decisions.md) | Each is a constant in `server/costforecast/` | `server/costforecast/strip.go`, `lifetimes.go`, [ADR-0020](../architecture/decisions/ADR-0020-expiring-blocks-are-stripped-by-cache-cost-behind-a-plugin.md) |
| 8 | Commit style | **Overturned by the owner 2026-12-09** ("8 switch"): commits are Conventional Commits, one task each. What had been chosen: new commits follow the existing history's style (**default**) | The owner has 518 commits in one style and was not asked to change it. [Decision 5](open-decisions.md) | Adopt the template's rule in the standing rules | `docs/guardrails/standing-rules.md` |
| 9 | Coverage pass | Bugs the pass fixed in production code, each with a test that fails without the fix (**strong**, but unreviewed). Five change what a user or a provider sees: the Gemini file upload sends its key in a header, not the URL; OpenAI-compatible chat completions now surface `reasoning` deltas as thinking; `crypto.Secret` prints `[REDACTED]` under every format verb; every command's usage line names the command, not its path; `psmithd` and the other commands run through a `run` function. Others: a Codex cancel no longer panics the server on a double close; a stream run whose provider was deleted no longer panics; `SetDefaultProfile` no longer deadlocks; a malformed model in the catalog no longer drops its whole provider | Each was a defect found by writing the test. None was verified against a live provider | Revert the fix and its test together | The uncommitted working tree; [the backlog](../todo.md) lists what was found and not fixed |
| 10 | Test storage | PsmithKit resolves every default on-disk location (the response cache, per-account caches, session-token files) through `PsmithStorage.supportRoot()`. When a test framework is loaded into the process it returns a temporary directory for that process, and each account-less cache gets its own file (**strong**) | Test runs had been writing into the owner's real `~/Library/Application Support/Psmith` since November: 1,580 account folders, and a shared default cache that one run's fixtures leaked through into another's results. Found 2026-12-10 when an unrelated Mac test began failing | Remove `PsmithStorage` and pass a cache location into every `AppModel` a test builds (about 30 call sites). Production code would then hold no test detection, and a new test could again forget | `clients/PsmithSwift/Sources/PsmithKit/PsmithStorage.swift`, `StorageIsolationTests.swift` |

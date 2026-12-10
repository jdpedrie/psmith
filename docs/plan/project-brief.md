# Project Brief

What the owner said the project is, in their words.
The [specification](../architecture/README.md) and the plan are written from
this page. It records what was said; the specification is where it is argued
and made precise.

Anything here that the owner did not say is marked as an agent's inference.
A question the owner left open is a row in
[the decision register](open-decisions.md), linked from the topic it came
up under.

**Status:** not taken by interview. Psmith was eight months old when it
adopted this system, so this page was drafted on 2026-12-09 by an agent from
what the owner had already written in the repository, and the gaps were put
to them as nine questions the same day. **The owner answered all nine on
2026-12-09**; their answers are under
[Later conversations](#later-conversations) and are worked into the sections
below, marked with the date. They have answered the questions. They have not
read this page end to end.

Quotations are from the documents named. Unquoted statements are the agent's
summary of those documents, not the owner's words.

## 1. The owner

John Pedrie. One developer, building this for their own daily use.

From the documents: "It is a personal project for one developer. Scope and
tradeoffs favor 'one person using this every day' over 'platform for many
tenants.'" ([design/overview.md](../design/overview.md))

How they want to work is recorded in
[the standing rules](../guardrails/standing-rules.md), which are drawn from
their own instruction files. They know Go, Postgres, Swift and provider APIs
well, want reasoning and numbers over summaries, and will challenge a result
that does not make sense (agreed 2026-12-09).

## 2. The project

Psmith, at `github.com/jdpedrie/psmith`. It has been renamed twice: the
remote is still `jdpedrie/reeve`, and the test database is still called
`clark`.

"Psmith is a self-hosted AI chat orchestrator. One Go server owns every
conversation, every provider credential, and every byte of model output.
Clients are thin: they render state and send commands, and they can
disconnect at any moment without losing work."

"Psmith is 'ChatGPT with any model, any provider, and a lot of
configuration.'" (both from [design/overview.md](../design/overview.md))

The problem it solves, in the same document: "When the iOS app backgrounds,
the OS kills its network connections and the in-flight provider stream dies
with them." The server consumes the stream whatever the client does, so
"Background the app, come back five minutes later, the answer is finished and
waiting."

What exists now: the server, an iOS app, a Mac app, a web client, 14 plugins
and five provider drivers, in daily use by the owner.

## 3. Users and use cases

One user today: the owner. The documents name these uses:

1. Chat with any model from any provider in one conversation, choosing the
   model per turn. "Ask Claude for code, hand the result to Gemini for
   review, settle it with GPT-5, all in one conversation."
2. Keep a reply when the phone backgrounds or the network drops.
3. Branch from any message. "A conversation is a tree, not a list."
4. Compress a long context "into a new context with a summary you edit
   before committing."
5. Carry configuration as profiles: "a system message, a default model,
   compression behavior, and a plugin pipeline, with single-parent
   inheritance."
6. Run tools: server-side plugins (web search, memory, image generation) and
   tools on the device the model calls mid-turn (Calendar, Reminders, Health,
   a notes folder).
7. Long-form play with a model: the game-master and council plugins, lettered
   choices, and expiring blocks all serve long conversations with a heavy
   system prompt. (Agent's inference from the plugin set and from the
   2026-12-09 conversation, where the owner described "a long context where
   the system message is forcing the model to generate a lot of boilerplate
   per-message".)

The ones a change must never break are 1, 2 and 7: any model per turn, a
reply that survives the client, and long conversations with a heavy system
prompt. The rest rank below those (agreed 2026-12-09).

## 4. The edges

What it does not do, from "What is deliberately not here" in
[design/overview.md](../design/overview.md):

- "No multi-provider abstraction framework."
- "No Temporal or workflow engine."
- "No runtime-loadable plugins. Plugins are compiled-in Go."
- "No end-to-end encryption of message bodies. The server's value is
  processing plaintext."
- Horizontal scale "is not a goal."
- "Multi-user sharing. Providers, profiles, and conversations are per-user."

What it must never do (the agent's wording, agreed by the owner
2026-12-09):

- Lose a reply because a client went away.
- Show a secret to a model, a log or an export.
- Let one user read another's rows.
- Spend money the user did not expect: the cost forecast and its warning
  exist for this.
- Change the text of a stored message on its own.

## 5. Goals

"it's mostly complete, just odds and ends, bug fixes, occasional new
features whn i think of stuff i want." (2026-12-09)

There are no milestones. Work comes from [the backlog](../todo.md) and from
what the owner asks for.

## 6. Technology

Decided, and in force in the code. Each has a decision record, reconstructed
on 2026-12-09 ([the index](../architecture/decisions/README.md)).

| Area | Choice |
|---|---|
| Server | Go, one binary (`psmithd`), plus an operator CLI (`psmith`) |
| Storage | Postgres with pgvector. `pgx` and `sqlc`, no ORM. goose migrations |
| Transport | ConnectRPC over HTTP/2 cleartext; a TLS proxy in front beyond localhost |
| Providers | A driver per vendor behind our own interface, with no multi-provider framework. Anthropic and OpenAI through their official SDKs; Gemini over plain HTTP |
| Apps | SwiftUI on iOS and macOS, sharing the `PsmithSwift` package |
| Web | templ and htmx, served by `psmithd` |
| Tests | stdlib `testing` and pgtestdb in Go; Swift Testing and snapshots in the apps |

Ruled out, with the owner's reasons, in section 4.

Conventions the owner has stated: every RPC has its own request and response
message; `context.Context` is passed, never created below an entry point;
generated code is never hand-edited; complete test coverage on everything
written (`CLAUDE.md` before adoption).

## 7. Data and risk

What it holds: the owner's conversations, in plaintext; provider API keys
and sign-in tokens, encrypted at rest under a master key; uploaded files;
embeddings of message text.

Money moves indirectly. Every send is billed by a provider against the
owner's key. A wrong cost forecast is silent until the bill.

Where a wrong answer is silent and expensive is the agent's reading, used to
pick [the coverage-critical list](../guardrails/coverage-critical.txt): the
auth interceptor, secret redaction, the cost forecast, the history builder
(what the model is actually sent), anything that deletes text from a
prompt, and list cursors. The owner agreed the list on 2026-12-09.

The owner's deployment: "docker via coolify, exposed to devices via tailnet."
The server is not on the public internet.

## 8. Rules and constraints

The owner's rules are in [the standing rules](../guardrails/standing-rules.md),
each marked with where it came from.

Said in the adopting conversation on 2026-12-09, in answer to five questions:

1. Commit their global preferences (terminology, no AI attribution, their
   prose voice) into this repository: "1 yes".
2. Test first: "2 adopt test first".
3. Hosted CI: "3 no ci for now".
4. Keep a short release runbook and drop the production change log, the
   planned-rollouts page and the monitoring backlog: "4 that's good".
5. Draft this brief from the documents and bring only the gaps: "5 agree".

And on the approach as a whole (keep the existing docs tree, reconstruct the
decision records and mark them for review): "sounds right, go."

## Gaps to put to the owner

None open. The nine that were here were answered on 2026-12-09
([Later conversations](#later-conversations)).

## Material read

| Source | What was taken from it |
|---|---|
| [design/overview.md](../design/overview.md) | What Psmith is, what it optimizes for, the stack, what is deliberately absent |
| The other documents under `docs/design/` | The components and their invariants, for the specification |
| [docs/todo.md](../todo.md) | What is unfinished, for the status table and the register |
| `CLAUDE.md` as it stood before adoption | The project conventions and the local setup |
| The owner's global agent instructions | Terminology, commits, comments, prose voice, how to work with them |
| Agent memory for this project | Corrections the owner gave on 2026-09-26, 2026-09-27, 2026-11-06 and 2026-11-25 |
| The conversation of 2026-12-09 | The five answers in section 8, and the expiring-blocks decisions |
| 518 commits from 2026-04-27 | Dates for the decision records |

## Later conversations

### 2026-12-09: the nine gaps

The agent put nine questions, each with what the documents suggested. The
owner's reply, whole: "1 agree. 2 agree. 3 agree. 4 it's mostly complete,
just odds and ends, bug fixes, occasional new features whn i think of stuff
i want. 5 agree. 6 docker via coolify, exposed to devices via tailnet. 7 any
real money spend must be approved for this project. 8 switch. 9 keep all".

What each "agree" agreed to is the agent's wording of the question, recorded
here so the answer can be read against it.

1. **About the owner.** Agreed: they know Go, Postgres, Swift and provider
   APIs well, want reasoning and numbers over summaries, and will challenge
   a result that does not make sense. They named nothing extra to explain
   and no part of the code to leave alone.
2. **What must work first.** Agreed: a reply surviving the phone going to
   the background, sending to any model per turn, and long conversations
   with a heavy system prompt (the game master, choices, expiring blocks).
   Tools, compression and branching rank below those.
3. **What it must never do.** Agreed: lose a reply because a client went
   away, show a secret to a model or a log, let one user read another's
   rows, spend money the user did not expect. The question also offered
   "change the text of a stored message on its own" as a candidate. The
   agent reads "agree" as including it; the owner did not single it out.
4. **Goals.** "it's mostly complete, just odds and ends, bug fixes,
   occasional new features whn i think of stuff i want." There are no
   milestones.
5. **Risk.** Agreed: the six entries on the coverage-critical list, with
   credential encryption and the ownership checks left off for the reasons
   given.
6. **Deployment.** "docker via coolify, exposed to devices via tailnet."
7. **Spend.** "any real money spend must be approved for this project."
   There is no threshold.
8. **Commit messages.** "switch": Conventional Commits, one task per commit.
9. **The starting-set rules.** "keep all".

### 2026-12-09: how a deploy happens

Asked nothing; the owner corrected an open point in the release runbook:
"coolify deploys on my action, not on every push."

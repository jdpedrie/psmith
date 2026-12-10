# Production release

How a change reaches `master` and the owner's deployment. Psmith has one
deployment: the owner's own `psmithd`, in Docker under Coolify, reached by
their devices over a tailnet. It is not on the public internet. There are no
other operators and no shared production environment, so this page is short.

## Who may do what

- **The owner's word, one step at a time.** Committing, pushing `master`,
  tagging and rebuilding the deployment are each their go. A go for one step
  is not a go for the next, and a go given in one session does not carry to
  another. Read-only checks need no go
  ([standing rules](../guardrails/standing-rules.md#production)).
- **An agent prepares and reports.** It never connects to the deployment.
- **Spend above the threshold needs the owner's approval first**
  ([the rule](../guardrails/standing-rules.md#spend)).

## Before

1. **`make ci` is green**, with the output in the report. If the change
   touches the iOS app, its tests and `make ios-e2e` ran too.
2. **The change carries its docs and its plan update** in the same commit.
3. **Migration numbers are contiguous.** `db/migrations/` is numbered
   `000NN_`. Two lines of work often claim the same number; the one that
   lands second renumbers, with every file that names it.
4. **Generated code matches its source.** After a change to `proto/`,
   `db/queries/` or a `.templ` file, `make proto`, `make sqlc` or
   `make web-generate` ran and the result is in the commit.
5. **The report says what the deployment needs**: a new migration, a new
   environment variable ([configuration](../operations/configuration.md)), a
   plugin that must be attached, anything to back out by hand.

## The steps

Each is the owner's, in this order.

1. Commit. One task, one commit, with a Conventional Commits message
   ([standing rules](../guardrails/standing-rules.md#git)). No AI attribution.
2. Push:

   ```bash
   git push origin master
   ```

3. Redeploy from Coolify. This is the owner's own action: a push does not
   deploy. The image runs `psmith install` before it starts
   `psmithd`, so migrations apply on start and there is no separate
   migration step ([installation](../operations/installation.md)).

4. Read it back: the version the server reports (the settings footer in each
   client shows the commit), then a send from a device on the tailnet.

A push and a deploy are separate steps and separate goes. `master` on the
remote can be ahead of what is running (owner, 2026-12-09: "coolify deploys
on my action, not on every push").

## Backing out

A migration has a `Down`. Code backs out by reverting the commit and
rebuilding. A migration that dropped or rewrote data does not back out: say
so in the report before it ships, and take a database dump first.

## After

Anything learned becomes a line in this runbook with its date, or a
[standing rule](../guardrails/standing-rules.md).

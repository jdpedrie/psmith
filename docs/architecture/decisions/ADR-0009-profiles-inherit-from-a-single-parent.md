# ADR-0009: Profiles inherit from a single parent

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/data-model.md`, `docs/design/plugins.md`, `docs/design/profile-sharing.md`, `server/profiles/`, `server/conversations/service.go`, `pluginapi/config.go`, the deleted `docs/architecture.md` (at `ba402ee`) and commits `f0e7828`, `a7abe5b`, `0352681` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

A conversation runs under a bundle of configuration: a system message, a default model,
compression behaviour, call settings and a plugin pipeline. We keep that bundle in a
profile so it is set once and reused. A family of personas shares most of it (the same
base prompt, the same default model), and copying it into each one means five rows to
edit when the base changes.

The first design gave the plugin pipeline all-or-nothing inheritance: a child with any
plugin row hid the parent's whole pipeline. The original `docs/architecture.md` argued
"explicit beats implicit-merge for ordering correctness". That lasted three weeks.
Commit `f0e7828` (2026-05-18) replaced it because a child that added one plugin lost
every plugin its parent had. Commit `a7abe5b` (2026-05-19) added per-field merge because
a child's `text_injector` text replaced the parent's text when the user wanted both.

## Decision

1. A profile has zero or one parent: `profiles.parent_profile_id`, a nullable
   self-reference (`db/migrations/00001_initial.sql`). There is no multiple inheritance
   and no mixin table.
2. For scalar fields, NULL means inherit. `profiles.Resolve` in
   `server/profiles/resolver.go` walks from the profile to the root and the first set
   value wins, per field: system message, default user message, the compression guide,
   mode, provider and model, and the title provider, model and guide. Name, description,
   `parent_only` and favorite are identity and never inherit.
3. Call settings in `default_settings` merge per field, not per blob.
   `MergeCallSettings` lets a child set temperature and inherit max tokens.
4. The walk stops at `MaxParentDepth` (16) with `ErrTooDeep` and returns `ErrCycle` on a
   loop. `UpdateProfile` refuses a parent that would create a cycle.
5. The plugin pipeline is the union of the chain's rows by plugin name
   (`layeredProfileChain` in `server/conversations/service.go`). The leaf-most row for a
   name sets its ordinal. The final order is ordinal, then name. A disabled row removes
   that plugin for the profile and everything below it. `conversation_plugins` rows
   apply last, as the leaf-most layer.
6. One plugin's config merges across layers in root-to-leaf order through
   `pluginapi.MergeLayeredConfigs` (`pluginapi/config.go`). The default is replace: the
   leaf-most layer with a value wins. A plugin marks a string field `MergeAppendString`
   to concatenate every non-empty layer, joined by a blank line. Only `text_injector`
   marks fields today (five of them).
7. System profiles are templates, not a profile type. `SystemProfileTemplates` in
   `server/profiles/system_profiles.go` holds two (Personal Assistant, Psmith Manager).
   `SeedSystemProfiles` inserts them as ordinary user-owned rows at login and at server
   start. They carry no flag and no parent link, and the user edits them like any other
   row.

## Alternatives considered

- All-or-nothing pipeline inheritance. This shipped first and lost for the reason above.
  Migration `00033_conversation_plugins_and_disabled.sql` added `disabled` as the way to
  get the old behaviour back per plugin.
- Replace-only config merge. It lost for text fields where each layer adds to the one
  above it. It stays the default for every other field.
- Copying the chain into one profile. We do this only at export: `ExportProfile`
  flattens by default and keeps the chain with `preserve_chain`
  ([profile-sharing.md](../../design/profile-sharing.md)).

## Consequences

- Editing a base profile changes every conversation under it, for any field the child or
  the conversation has not set.
- A child cannot delete a parent's plugin row. It subtracts with a disabled row of its
  own.
- Two attachments of the same plugin name collapse into one in the merge. That is why
  registered MCP servers attach as `mcp:<id>` ([plugins.md](../../design/plugins.md)).
- `server/profiles/resolver_test.go` holds points 2 to 4.
  `server/conversations/service_plugins_merge_test.go` holds points 5 and 6.
- The seeder matches templates by name and has no early return on
  `users.system_profiles_seeded`, so a template the user deleted or renamed is inserted
  again at the next login or start. The comment on `SystemProfileTemplate` says the
  opposite. Nothing tests either behaviour.
- Per-user ownership of profile rows belongs to
  [ADR-0016](ADR-0016-every-row-has-an-owner-and-nothing-is-shared.md).

## Reversal

Dropping inheritance means flattening every chain into self-contained rows. The
flattened export already computes that result, so the migration is mechanical. Moving to
multiple parents is the expensive direction: every first-set-wins rule in `Resolve` and
the ordinal rule in the pipeline merge needs a tie-break between siblings. We would want
evidence that users build chains they cannot express with one parent before paying that.

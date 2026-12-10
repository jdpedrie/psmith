# ADR-0010: Plugins are compiled-in Go with opt-in interfaces

**Status:** Accepted · **Date:** 2026-04-27 · **Owner:** John Pedrie

Reconstructed 2026-12-09 from `docs/design/plugins.md`, `docs/design/overview.md`, `pluginapi/README.md`, `plugins/README.md`, `plugins/all/`, `pluginapi/deps_test.go`, `docs/todo.md`, the deleted `docs/architecture.md` (at `ba402ee`) and commits `0b57cef`, `ad1cece` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

Psmith shapes a conversation in many places: the system prompt, the outgoing user
message, history at prefix-build time, stored content at display time, and tools. One
feature often needs several of those at once. The original `docs/architecture.md` gives
the example: lettered choices "need a system-prompt instruction, an outbound
history-strip, and a display rewrite to all stay coherent". Separate primitives drift.
One unit with one config row does not.

The project is one developer and one binary
([ADR-0003](ADR-0003-one-go-binary-and-one-postgres.md)).
[overview.md](../../design/overview.md) names the price of that simplicity: "plugin"
means "compiled-in Go". The original doc is blunter: "runtime-loadable plugins are not a
stated requirement".

## Decision

1. A plugin is a Go type compiled into `psmithd`. There is no runtime loading: no
   `plugin.Open`, no WASM, no subprocess protocol for plugin capabilities. Adding a
   plugin is a recompile.
2. The required interface is three methods: `Name`, `DisplayName`, `Description`
   (`pluginapi/plugin.go`). Every behaviour is a separate capability interface
   (`SystemPrompter`, `HistoryTransformer`, `ToolProvider`, `ContentRenderer` and the
   rest). A plugin implements only the ones it needs.
3. The runtime detects capabilities by type assertion at the call site that cares. A
   plugin does not declare them a second time. The `Pipeline` fan-out methods in
   `pluginapi/` run each capability at its one point in the turn, in pipeline order.
4. Each built-in plugin is one package in one folder under `plugins/`. The folder name
   is the registered name, which is a database value.
5. A plugin registers from `init()` through `pluginapi.Register`, which panics on an
   empty name, a nil constructor or a duplicate.
6. `plugins/all/all.go` blank-imports every plugin so its `init()` runs. `cmd/psmithd`
   imports `plugins/all`.
7. `pluginapi/` is the contract a plugin compiles against. It does not import service
   packages. Its module-local dependencies are a whitelist of two: `server/providers`
   (for the `WireMessage` and `Chunk` aliases) and `server/modelmeta`, which comes with
   it. `pluginapi/host/` holds the capabilities the host gives a plugin and imports
   nothing else in the module.

## Alternatives considered

- Subprocess or WASM plugins. The original `docs/architecture.md` rules them out unless
  the owner asks, because runtime loading was never a requirement and compile-time
  providers already set the pattern.
- `hashicorp/go-plugin`. Surveyed 2026-07-28 and parked (`docs/todo.md`, "Dynamic
  plugins"). It costs 13 modules, including grpc in a repo that is pure ConnectRPC. MCP
  already serves as the dynamic system for tools, so the remaining prize is the non-tool
  capabilities only.
- One flat `plugins` package holding the framework and every plugin. This shipped first,
  in a 1221-line `plugins.go`. Commits `0b57cef` and `ad1cece` (2026-07-28) split it so
  the contract is a package you can point at and its dependency weight can be pinned.

## Consequences

- A plugin that only injects a prompt implements one interface. An unused capability
  costs one failed type assertion per pipeline pass.
- A typo in a method signature compiles and silently drops the capability, because
  nothing asserts that a plugin meant to implement an interface. Nothing enforces this
  beyond each plugin's own tests.
- A plugin folder with no blank import builds, passes its tests, and does not exist at
  runtime. `plugins/all/all_test.go` derives the expected set from the directory listing
  and fails on the omission.
- `pluginapi/deps_test.go` holds point 7. `TestContractDependencyWeight` fails on any
  new module-local import. `TestHostIsSelfContained` holds `pluginapi/host` to zero.
  Commit `0b57cef` says both were checked to fail when violated. Adding to the whitelist
  is a deliberate edit to that test.
- `WireMessage` and `Chunk` are public API by alias. Changing them in `server/providers`
  breaks plugins, and nothing in that package says so.
- Users who want a tool without a recompile write an MCP server and attach it through
  the `mcp` plugin. Tools are owned by
  [ADR-0015](ADR-0015-tools-loop-on-the-server-and-device-tools-run-on-the-client.md).

## Reversal

The sources already plan one. `plugins/all/all.go` calls itself "a placeholder, not a
design", and `pluginapi/README.md` says registration "gets redesigned with dynamic
plugins", around activate-by-config and hot-swap. The parked survey in `docs/todo.md`
records what that takes: put the process boundary at the `Pipeline` fan-out so cost is
one round trip per send, not messages times plugins, and start with the once-per-send
capabilities plus `ExecuteTool`. The evidence that would justify it is a real
out-of-tree plugin that needs a non-tool capability. Until then this record stands, and
the capability-interface half of it survives either way.

# ADR-0017: iOS is the reference client and shared code lives in PsmithKit

**Status:** Accepted · **Date:** 2026-06-13 · **Owner:** John Pedrie
Reconstructed 2026-12-09 from `docs/clients/ios-reference.md`, `docs/clients/client-spec.md`, `docs/design/overview.md`, `clients/PsmithSwift/`, the `psmith-mirror-screen` and `psmith-vertical-slice` skills under `.agents/skills/`, `docs/clients/architecture.md` as of commit `ba402ee`, and `docs/ios-plan.md` as of commit `b092b01` by an agent, from decisions already in force. The owner has not yet read this record.

## Context

We ship two native apps, Mac and iOS, from one developer's time. The Mac app
came first (commit `b6f9e35`, 2026-04-30). The iOS app is the one that gets
used every day: [overview.md](../../design/overview.md) calls it "the reference
client and the one the author uses daily." The server exists because of iOS,
since a backgrounded iPhone loses its provider stream (see
[ADR-0002](ADR-0002-the-server-owns-provider-traffic-and-history.md)).

Two apps written separately drift. The first client design
(`docs/clients/architecture.md`, commit `ba402ee`, 2026-04-27) put the answer
in from the start: "Two app targets, one shared Swift Package." The iOS plan
(`docs/ios-plan.md`, commit `b092b01`, 2026-05-03) estimated what that buys:
about 100% of view model logic shared, about 40% of screen layouts.

The date on this record is 2026-06-13, when
[ios-reference.md](../../clients/ios-reference.md) first named iOS the
reference (commit `504c860`). The shared package is older, from the first
commit.

## Decision

1. iOS is the reference implementation of the
   [client spec](../../clients/client-spec.md). When the spec and the iOS code
   disagree, the iOS code is what ships and the spec is what we fix.
2. Non-UI client code lives in `clients/PsmithSwift/Sources/PsmithKit/`, never
   in an app target. That covers the generated stubs (`Generated/`),
   repositories (`Repository/`), view models (`ViewModels/`), the stream hub
   (`StreamSubscriber/StreamHub.swift`), the cache, accounts, the outbound
   queue and device-tool dispatch.
3. A view with no AppKit or UIKit dependency lives in
   `clients/PsmithSwift/Sources/PsmithUI/` (`Atomic/`, `Composite/`,
   `PluginRenderers/`). Both apps import it.
4. The app targets (`clients/psmithd-ios/`, `clients/psmithd-mac/`) hold
   screens, navigation, window or scene plumbing, and platform glue such as
   EventKit and HealthKit tools.
5. A feature that exists on one app gets its counterpart on the other. The
   `psmith-vertical-slice` skill makes the Mac view and the iOS view two
   layers of the same slice. The `psmith-mirror-screen` skill builds the
   missing side, in either direction, and prefers hoisting the view into
   PsmithUI over writing it twice.

## Alternatives considered

The sources record no alternative that was weighed against a shared Swift
package. They record one narrower choice. When a screen exists on one app
only, the `psmith-mirror-screen` skill allows a parallel view written against
the same view models, and prefers extracting the existing view into PsmithUI
first. The parallel view is for screens whose chrome really differs.

## Consequences

- A new RPC reaches both apps through one repository method and one view
  model. Behavior is identical because both apps bind the same `@Observable`
  instance.
- Layer 1 tests cover both apps at once, because they test PsmithKit (see
  [ADR-0019](ADR-0019-tests-run-against-real-postgres-and-a-live-server.md)).
- Screen layout and navigation are still written twice. `NavigationSplitView`
  and a push stack don't share.
- Code in PsmithKit can't import AppKit or UIKit. Platform calls go through a
  protocol in the package with one implementation per app.
- A feature shipped on one app only is unfinished. The vertical-slice skill
  says it: "Don't skip the iOS layer because Mac works."
- Nothing enforces any of this. No lint stops a repository or a view model
  from landing in an app target, and no check compares the two apps' screens.
  The convention lives in the two skills and in `ios-reference.md`.
- The web client is outside this rule. It shares no Swift and calls the
  services in process (see
  [ADR-0018](ADR-0018-the-web-client-is-server-rendered-inside-psmithd.md)).

## Reversal

Naming a different reference client is a documentation change: rewrite
`ios-reference.md` against that client. It is justified when the owner's
daily use moves. Splitting the shared package means duplicating PsmithKit's
71 hand-written source files (repositories, view models, streaming) into
each app. Only
a second platform that can't run Swift would justify that, and the web
client already took the other route.

# iOS reference client

The iOS app is the reference implementation of the [client spec](client-spec.md). It dogfoods the whole contract, so when the spec and the iOS code disagree, the iOS code is what actually ships and the spec is the thing to fix. This document maps the spec's concepts to concrete Swift types and explains the layering, so you can read the spec and then find the code that implements each part. The Mac app shares the same `PsmithKit` and `PsmithUI` packages but is knowingly behind on parity; treat iOS as the reference.

To build and run the app (prerequisites, the simulator loop, running on a device), see [building-ios.md](building-ios.md). This document is about how it works internally.

## Package layout

The Swift code is three targets:

- **PsmithKit** (`clients/PsmithSwift/Sources/PsmithKit/`) is the shared, non-UI layer: the generated RPC stubs, repositories, view models, streaming, accounts, offline, device-tool dispatch, and domain types. Almost everything load-bearing lives here so iOS and Mac share it. The project convention is that non-UI code belongs in PsmithKit, not in an app target.
- **PsmithUI** (`clients/PsmithSwift/Sources/PsmithUI/`) is shared SwiftUI atoms (for example `MarkdownText`).
- **psmithd-ios** (`clients/psmithd-ios/PsmithiOS/`) is the iOS app: the screens, and the iOS-specific device-tool implementations that touch EventKit, HealthKit, and the file system.

## Layering

The stack is four layers, top to bottom:

1. **SwiftUI views** (psmithd-ios) read `@Observable` view models from the environment.
2. **View models** (`PsmithKit/ViewModels/`), all `@Observable @MainActor`, own UI state and call repositories.
3. **Repositories** (`PsmithKit/Repository/`) wrap the generated RPC clients, integrate the cache, map errors, and own pagination and timeouts.
4. **Generated RPC clients** (`PsmithKit/Generated/`), the Connect-Swift `Psmith_V1_*ServiceClient` stubs.

Dependency injection is constructor-based and hangs off `PsmithClient` and `AppModel`. `PsmithClient` (`Repository/PsmithClient.swift`) is built per account from a host URL, a token store, an auth-state object, and an optional cache, and it holds every repository instance. `AppModel` is the per-account top-level state holder; it owns the `PsmithClient`, the shared view models (`ProvidersViewModel`, `ProfilesViewModel`), the `StreamHub`, the `OutboundQueue`, connectivity, and device-tool dispatch.

## Networking and auth

`PsmithClient` configures a Connect `ProtocolClient` with the proto codec and an `AuthInterceptor`, over a `URLSession` whose request timeout is deliberately long (about ten minutes) so the server's own idle timeout fires first and delivers a clean terminal event rather than the client tearing down a slow-thinking turn.

`AuthInterceptor` (`Auth/AuthInterceptor.swift`) reads the bearer token from a `TokenStore` and stamps `Authorization: Bearer <token>` on every unary call and stream start, and it flags the auth state for re-login on a 401. `TokenStore` is a protocol with a keychain-backed implementation for the app and an in-memory one for tests, namespaced per account.

## Streaming

Two types implement the spec's streaming and reconnection contract:

- **StreamSubscriber** (`StreamSubscriber/StreamSubscriber.swift`) wraps one `SubscribeStream` call as an `AsyncStream` of events. It implements the resume contract: on a transport drop it reconnects with exponential backoff and resubscribes from `lastSeenSequence + 1`, dedupes by tracking the next expected sequence, and surfaces a typed failure if retries are exhausted. It yields chunk events, then exactly one terminal event, then finishes. `PsmithChunk` is the Swift form of the chunk vocabulary, with cases for every chunk type.
- **StreamHub** (`StreamSubscriber/StreamHub.swift`) is the app-lifetime owner of active subscriptions, keyed by conversation id (one stream per conversation). Each active stream accumulates the live assistant text, the live thinking with start and finish timestamps, the in-flight tool calls, the last sequence (the resume cursor), and any pending elicitations. Because it is `@Observable` and view models read through it, streamed chunks drive SwiftUI updates automatically. The hub also tracks unseen conversations (persisted so "new message" markers survive a restart) and forwards `DEVICE_TOOL_USE` chunks to the device-tool dispatcher.

The key design point: the hub holds streaming state, not the view. A `ConversationViewModel` reads the live text through the hub, so the stream survives the view being torn down and rebuilt, and reattaching to a conversation is just reading the hub entry.

## Repositories

In `PsmithKit/Repository/`, one facade per service:

- **ConversationsRepository** — list (paginated, filterable), get, create, delete, and `sendMessage`, which initiates a streaming run.
- **ProfilesRepository** — profile CRUD with the resolve option and the sparse update / clear-fields pattern.
- **ModelProvidersRepository** — providers and models, templates for onboarding.
- **FilesRepository** — client-streaming upload, signed-URL fetch (grafting the host onto a path-only URL), list.
- **AuthRepository** — login, who-am-I, logout.
- **EmbedderRepository** and **LangfuseRepository** — settings panels.
- **DeviceToolsRepository** — `registerCapabilities` and the respond POST.
- **ElicitationsRepository** — the elicitation respond POST (plain HTTP, not Connect).
- **EventsSubscriber** — the account-events stream.

Repositories write successful list and get responses into the cache, fall back to it on network failure (offline reading), and expose explicit `cached*` reads for the cache-first entry path: the conversations list and every conversation entry hydrate from cache instantly and then revalidate over the network. The transcript cache is also WRITE-THROUGH for in-place mutations: every view-model path that changes `messages` without a full fetch (send append, terminal settle, edit, delete, fork-send) pushes the current array back via `cacheTranscript`, so re-entering a conversation hydrates the state you just left — not the last full load with the new turn popping in when the network catches up. The server-push sync layer (2026-07-21): `EventsSubscriber` dispatches `ConversationChanged` account events into AppModel, which fans out to a debounced list refresh (wired by the platform root) and to the open conversation's `refreshIfStale()` via StreamHub's change-observer registry. The staleness check is one `GetConversation` compare (active context id, leaf, `updated_at`) — the full chain re-fetch only runs when something moved, which also makes the client's own event echoes cheap. Foreground triggers (iOS scene activation; Mac window focus and ⌘R "Reload From Server") run the same pair, covering events lost while the push stream was suspended.

## View models

In `PsmithKit/ViewModels/`, all `@Observable @MainActor`:

- **AppModel** — per-account root; owns the client, shared view models, stream hub, outbound queue, connectivity monitor, and device-tool dispatcher. Lives longer than any view.
- **ConversationViewModel** — per-conversation: the conversation snapshot, active context, messages, draft, pending attachments, and the read-through to the hub for streaming state. Recreated per conversation-view appearance.
- **ConversationsModel** — the sidebar: conversations and profiles, list mode (all, by profile, search), order, and search query.
- **ProvidersViewModel** / **ProfilesViewModel** — the provider and profile lists, held on `AppModel` for the session.
- **EmbedderViewModel** / **LangfuseViewModel** — the settings panels.
- **ConnectivityMonitor** — polls health to track reachability and drives the offline affordances.

## Multi-account

Three types in `PsmithKit/Accounts/`: `Account` (a client-generated id, host, username, optional label, created-at), `AccountStore` (persists the account list and active id, thread-safe), and `AccountManager` (`@Observable @MainActor`, holds one `AppModel` per account and switches the active one instantly without re-login). The manager migrates a legacy single-account install into the first account on first run.

## Offline

- **OutboundQueue** (`OutboundQueue.swift`) persists queued `SendMessage` args and drains them in order when connectivity returns, stopping at the first failure to preserve ordering. `ConversationViewModel.send` routes to the queue when offline instead of firing the RPC.
- **PsmithCache** (`Cache/Cache.swift`) is a SwiftData actor, one store per account, with a size cap and oldest-first eviction. Repositories read through it. If SwiftData fails to initialize, the app runs cacheless rather than crashing.
- **Launch with the server down** lands on the cached chats under the offline banner, never on the onboarding wizard. `restoreSession` gives the server 1.5s when a cached identity exists, then signs in from cache and keeps validating in the background. `ProvidersViewModel.needsOnboarding` is true only on the server's word, so a cached provider list or a failed probe can't trigger the wizard. The splash lifts after 3s whatever the network is doing.
- **Reconnect** is `ConnectivityMonitor.onReconnected`, fired on an offline-to-online flip and not on the first probe. `AppModel.reconcileAfterReconnect` reloads providers, refreshes the chat list, kicks the events stream, re-registers device tools and adopts running streams. An open conversation re-runs its entry loads (`reloadAfterReconnect`), since its model list, contexts and panel menu have no cache.

## Device tools

`DeviceToolRegistry` and `DeviceToolDispatcher` (`PsmithKit/DeviceTools/`) implement the client side of the device-tool contract. The registry maps a tool name to a handler closure (`async throws (Data) -> Data`); the dispatcher registers the supported set with the server (`registerCapabilities` with device attributes), receives forwarded `DEVICE_TOOL_USE` chunks from the hub, runs the handler off the main actor, and posts the result back through `DeviceToolsRepository.respond`.

The iOS-specific handlers live in `psmithd-ios/PsmithiOS/DeviceTools/`: `CalendarTools` and `RemindersTools` over EventKit, `HealthTools` over HealthKit (a no-op on iPads without Health, permissions requested on first use), and `ObsidianTools` over a security-scoped vault bookmark (registered only when a vault is bookmarked). They register at app launch.

## Elicitation

`PsmithChunk` carries an elicit case (id, message, JSON schema). The hub queues it as a pending elicitation on the conversation's stream; the conversation view renders the form in the composer's place (`Chats/ComposerSlots.swift`; a password-format field becomes a secure field); and `ElicitationsRepository.respond` posts the answer (accept / decline / cancel, with content on accept) to the elicitation respond endpoint. On success the hub clears the pending entry.

## File upload and images

`FilesRepository.upload` streams a header then chunked bytes and returns the file metadata. The conversation view model holds pending attachments and passes their ids to `sendMessage`. For display, a message carries attachment metadata only; the view fetches a signed URL and renders the image with a thumbnail and lightbox.

## Screens

The app is one navigation stack behind an auth gate (`RootView`). It follows the "Psmith iOS redesign" canvas; [ios-redesign/plan.md](ios-redesign/plan.md) has the tokens, the rules and the decisions. There's no tab bar and no sheet: Settings, adding an account and every conversation page push onto the stack, and confirmations happen in place.

- **Chats** (`Chats/ChatsRoot.swift`) is the root: the conversation list with filter chips (All, Archived, each profile), a sort control, select-many, swipe actions with in-row delete confirm and rename, and a bottom glass bar with search and new conversation. The account avatar's menu switches accounts, adds one, and opens Settings. A price the server changed on one of the user's models shows as a dismissable note above the first conversation (`PriceChangeNote`, [ADR-0023](../architecture/decisions/ADR-0023-enabled-models-prices-follow-the-catalog.md)); it is loaded at launch, on return to the foreground, and when the server reports a provider change.
- **ConversationView** (`Chats/ConversationView.swift`) renders the transcript, the glass composer (model chip and call settings by the thumb, the "+" tray in place of the keyboard), and the composer slot, where compress, summary review, the archived bar and tool input replace the composer. Its pages push as `ConversationPage`: Info (`Pages/ConversationInfoScreen.swift`), models, call settings, full text and images.
- **Settings** (`Settings/SettingsRoot.swift`) pushes every page; Models lives under `Settings/Models/`. Pages with an explicit save model show the glass save bar.
- **Shared parts** live in `Kit/`: `IKTokens.swift` derives every surface from the theme in light and dark, `IKParts.swift` holds glass, groups, rows, buttons, confirm and slot cards, and the `IK*Parts.swift` files hold each area's additions.

- **Transcript metadata is quiet by default.** Replies carry no role label, token line or timestamp; the bubble and full-width text already say who's speaking. A reply names its model only when it differs from the reply before it (`ConversationViewModel.modelChangeMessageIDs`). The cache dot shows only on prompts past 4,096 tokens, below which providers don't cache, and never for a miss on the conversation's first metered reply, which nothing could have warmed. The info button on a reply opens its usage inline under it (tokens, cache, cost, time). Settings → Appearance → Show turn details (`AppPreferences.showTurnDetails`, per device) brings all of it back inline.
- **Context meter.** The chat carries no context-size message. The Info button in the navigation bar is a ring (`ContextMeterRing` in `Chats/CostWarningParts.swift`): context tokens over the user's warning level, quiet under 90%, yellow from 90%, red and full from 100%, an empty track when no level is set. It has no number in it; VoiceOver reads the percent. The size is the server's count when the driver has a counter, else the last reply's prompt plus its output (`ConversationViewModel.contextTokens`). The level is a synced preference (`PreferencesService`, `AppModel.preferences`), set in Settings → General. Info's Context tab keeps the numbers against the model's window.
- **Cost label.** When the next message's input is predicted to cost more than the threshold, the composer's bottom row shows one caption line before Send (`ComposerCostLabel`): "about $0.94" on a phone, "Cache expired · about $0.94" where the pane is 560 points or wider. It steps down whole (reason and amount, then "about $0.94", then "$0.94") and takes no height, so the composer never moves. The wordings are `CostWarning`'s in PsmithKit; VoiceOver always gets the full sentence. The label waits once for `costWarningNextChange` so it appears when the cache runs out with nobody typing, and reads the clock again when the app comes back to the foreground. The threshold is global (Settings → General: a share of the model's input price, or a fixed amount) with a per-model override on the model's page; Info's Settings tab reads out the one in force and links to both. Saving either posts `psmithCostThresholdChanged`, and an open conversation refetches its forecast.
- **New conversations** are drafts until their first message: "+" pushes `ConversationView(newConversation:)` over `ConversationViewModel.draft(...)`, and nothing exists on the server until the first `send()` creates the conversation and sends into it, so backing out leaves no empty conversation. The draft starts from the default profile when one is set, previewing the system, context and welcome rows the create will seed and putting the profile's default model on the chip. The "Choose a Profile" pane under the header (`Chats/DraftProfilePane.swift`) is a horizontal strip of profile cards; tapping one restarts the preview from that profile. A model the user picks in the draft is written at create; an inferred default isn't, so it keeps following the profile. The pane, and the draft, end at the first send, and the same view model carries on as the real conversation.
- **Settings** (`Settings/SettingsRoot.swift`): a data section (providers, profiles, plugins) and a settings section (general, appearance, notifications, privacy, cost, Langfuse, embedder, Obsidian vault, device-tool activity).
- **Auth** (`LoginView.swift`): server-URL entry then credentials, deduplicating accounts by host and username.

`ConversationView` is also where the hard-won scroll behavior lives — since 2026-07-21 an inverted (bottom-anchored) list: the transcript renders through a y-flip with the newest message at content offset 0, which makes entry, the scroll-to-bottom pill, and the send pin exact by construction. The full architecture, the flip's iOS 26 workarounds (scroll-edge fade, mirrored safe-area margins), and the failure taxonomy live in [chat-scroll.md](chat-scroll.md).

Per-message actions live in a custom long-press menu (`Chats/MessageActionMenu.swift`), NOT `.contextMenu`: the system menu's lift animation portals the pressed row into an unflipped window-level container, which renders it upside down inside the inverted transcript, and no public API reaches the portal. The menu is an overlay hoisted to the conversation pane via `model.actionMenuMessage` — dimmed backdrop, upright excerpt card, glass action card with a quick row (Copy, Read, Regenerate) over Select Text, Edit, Usage and Cost and Delete; delete turns the message itself into a confirm card instead of stacking an alert. Two knock-on choices ride along: transcript rows render `MarkdownText` with selection OFF (the `markdownTextSelectable` environment key) because the selection interaction's UIKit long-press outcompetes the menu gesture — the menu's Select Text turns selection on for that reply alone, in place; and the collapsed system/context strip uses explicit tap + long-press gestures instead of a Button, because a Button fires its action on release even after a long hold (sim-verified: the strip expanded instead of opening the menu). The hold itself is a real `UILongPressGestureRecognizer` (`Chats/MessageLongPress.swift`, attached with `messageActionsOnLongPress`), not SwiftUI's `.onLongPressGesture`: on device the SwiftUI gesture lost its arbitration with the scroll view's pan intermittently and the menu never opened, which no simulator tap reproduced. The UIKit recognizer gets the same arbitration the system context menu had. The compression summary card uses the same menu on iOS; its `.contextMenu` is macOS-only.

Back navigation in the conversation is deliberately edge-only. iOS 26 added a second pop gesture (`UINavigationController.interactiveContentPopGestureRecognizer`) that recognizes a rightward drag anywhere in the content area; in a transcript full of horizontally scrolling code blocks and tables, any drag that misses one popped the screen (user-reported). `BackSwipeLimiter` (`Chats/BackSwipeLimiter.swift`) is a zero-size UIKit probe that disables just that recognizer while the conversation is frontmost and restores it on disappear; the classic edge swipe (`interactivePopGestureRecognizer`) stays active — per Apple's docs the content recognizer only covers "cases that are not covered by the interactive pop gesture recognizer", and the limiter logs both recognizers' states to the `BackSwipe` os_log category so a regression is visible in `log show`. Every other screen keeps the system-default swipe-anywhere behavior. Gesture-recognizer wiring isn't reachable by the L1/L2 suites; the verification is behavioral (mid-screen drag stays put, documented in the commit).

## Tests

Two layers, run by `make swift-test` ([building-and-codegen.md](../operations/building-and-codegen.md)). Layer 1 drives every public repository and view-model method against a freshly spawned local `psmithd` with its own database, a real client-to-server integration test. Layer 2 renders load-bearing SwiftUI views against committed PNG baselines. The project rule is that a Swift change ships with the matching L1 or L2 coverage; the full plan is in `testing-plan.md`.

The iOS app adds a third target, `PsmithiOSSnapshotTests`, hosted in the app. `IKHarness.swift` renders a real view in a window on the app's scene, so Liquid Glass composites, at 375, 390, 402 and 440 points in light and dark, with the boards' safe areas. Probe tests mount each screen with its board's own content and write PNGs (set `TEST_RUNNER_PSMITH_SNAP_OUT` to choose the folder), which are compared with the board renders. Event tests drive the interactive pieces (swipe and confirm in place, rename, select many, send and stop, the composer slot, save bars) and were each checked to fail with the behavior broken. Run them with `xcodebuild -scheme PsmithiOS test` on a simulator.

## What is not built

Worth knowing if you read the code expecting it: there is no local draft persistence beyond the in-memory composer draft, push notifications are plumbed but not backed end to end, and deep call-settings tuning lives in the profile and conversation settings screens rather than on the composer. The Mac app trails iOS on parity generally.

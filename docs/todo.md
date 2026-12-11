# Psmith — deferred work

Master list of known-deferred items. Update as new deferrals are introduced and as items get done. Cross-references go to the relevant package or doc section.

The architecture doc's "Open threads" section captures the *strategic* deferrals (encryption, sharing model, transform pipeline, vision/files, tool use). This doc is the *tactical* version: in-flight TODOs left during implementation, plus a priority view of what's missing from the main system.

---

## Provider sign-in (shipped 2026-11-17, never run against the real providers)

Design: [design/provider-sign-in.md](design/provider-sign-in.md). Server, web, PsmithKit, Mac and iOS are in, all tested against `server/providerauth/authtest`.

- Nobody has run either flow against real OpenRouter or ChatGPT. The stand-in is strict about PKCE, one-use codes, rotating refresh tokens and signed ID tokens, but it is our reading of the docs. The first real sign-in is the test of that reading. Most likely to differ: the error body on a dead refresh token, whether `client_id` comes back on the callback for a new registration, and whether OpenRouter accepts an `http://` callback that isn't localhost.
- iOS on a real device is unverified: whether the loopback listener survives while the system sign-in sheet is up, and the non-private sheet with Safari's cookies and its consent prompt. The simulator runs the real sheet in a private session.
- Plan usage rejects hosted tools and the Files API. The `chatgpt` preset drops sampling settings and never stores, but nothing yet stops the image generation plugin or a file upload from being tried on a plan provider. They fail upstream with `subscription_sharing_unsupported_capability`.
- The conversation settings card should say which settings a plan provider ignores (temperature, top-p, output length).
- A tool loop that makes a second upstream request more than an hour after the first reuses the driver it was built with, and so an expired token. Rebuild the driver per request inside the loop if that shows up.
- Web: a second ChatGPT account can't be added, because Add provider hides a tile once that provider exists. The server labels a second account with its email; only the tile rule blocks it.
- Web: signing in again from a browser on another machine shows the paste card on the provider page. No board covers that state.
- iOS: a ChatGPT provider's detail has no rename. The board drops Edit, and the label is the only thing it would have edited.
- iOS: onboarding hides sign-in-only presets, because its key step can't add them. No board for sign-in during onboarding.
- Mac: a ChatGPT provider's Connection tab drops the model catalog row. The template's catalog id is `chatgpt` and the row stores `openai`.

## Expiring blocks (shipped 2026-12-09)

Design: [design/expiring-blocks.md](design/expiring-blocks.md).

- The Anthropic driver sets one cache marker. Any mid-prefix change (a strip, an edit, a branch) on a chain longer than about 20 blocks loses the cached system prompt as well. A second marker on the system prompt would keep it. Measured in the probe: strip-every-turn read 0 cached tokens from turn 12 on.
- The probe's simulated cache holds every point inside a prefix. Real caches don't. Its test ratios (49% and 35% over never) understate the real ones (7.7x and 2.3x).
- Gemini's free tail is one cache step (2,000 tokens, `geminiImplicitStepTokens`). The recap shape changed bytes about 1,750 Gemini tokens back and was also free, so the real limit may be higher. Measure a lifetime long enough to push the change 4,000 and 8,000 tokens back.
- The free tail compares against our 4-characters-a-token estimate, not the provider's count. Gemini counted about 25% fewer tokens than the estimate on the probe's text, so the window is a little tighter than 2,000 real tokens.
- The OpenAI probe result is not trustworthy (timeouts, a 400). Rerun both shapes there. If it matches longest-prefix in 128-token steps as documented, the plain comparison it gets today is already right. Other openai-compatible endpoints (some route to Anthropic) also get the plain comparison, which undercounts on a marker cache.
- The embeddings worker has no pipeline, so it unwraps the inline tag as written whether or not the conversation has `expiring_blocks` on, and it knows none of the plugin's defaults. A bare `<expires>` hidden by default is embedded. Give the worker the conversation's rules.
- Turning `expiring_blocks` off mid-conversation puts stripped blocks back on the wire. One cache miss, no warning.
- Tool results are not covered. They are where the larger savings are. An expired result has to be replaced with a stub, never removed, because providers require the result to stay in the transcript.
- User messages can't carry a block.
- The 20-turn horizon is a constant (`costforecast.StripHorizonTurns`). No setting.
- A model with a price but no resolvable cost-warning threshold reads as "no price" to the strip rule (the forecast comes back unavailable), so it strips at once even on a warm cache. Only reachable with the fixed threshold set to zero.
- The cost forecast doesn't predict a strip, so it reads slightly high on the send that makes one.
- A reply that is nothing but hidden blocks has an empty `display_content`, and web (and likely the apps) fall back to raw `content` when that is empty, so the tags show. Needs a way to say "empty on purpose".
- A plugin rule marked `Hidden` is hidden once the reply settles but not while it streams. Clients only know the inline tag; plugin rules would have to travel on the conversation, as streaming component tags do.
- Search results and message export return raw `content`, tags included.
- `Capabilities` (and its proto) has no flag for `ExpiringBlockProvider`, so plugin listings don't show it.
- Nothing in the UI shows what was stripped or what it saved. The decision is in the server log only (`expiring blocks`).

## Web redesign

The web client is rebuilt to the "Psmith web design" canvas ([clients/web-redesign/plan.md](clients/web-redesign/plan.md), [clients/web.md](clients/web.md)). What's left:

- **First-run setup** turns on the first three discovered models when none are enabled. That's a choice, not a board.
- **Review's summary** scores 1.7 against its board. Probing ruled out the box (padding, overflow, list indent, flex shrink, font): the first bullet wraps one word later than the board does, and the lines below it sit about a pixel low. Neither moves with any single CSS change; it's text layout, not a misplaced box.
- **No plugin draws `plugin:` actions inside a reply yet.** The route exists end to end (fragments name their plugin, web, Mac and iOS send the action, `InvokePluginAction` accepts a plugin with no panel); only `context_packs` takes actions today, from its panel.
- **External MCP servers can't elicit.** The elicitation card names who is asking, but only Psmith's own tools elicit: `plugins/mcp` doesn't forward a server's `elicitation/create` request.
- **Left from the 2026-11-09 todo pass (web):** boardcheck's pixel scores weren't run for the new and changed boards (PhoneRowMenu, ListEmptyFilter, ListEmptyArchive, ListLoadError, ContextCharts, PluginConfigList, ReviewStopped, InspectorInfoError, InspectorSettingsLocked, SettingsProviderCompat, SettingsModelManual, SettingsLangfuseSetup, SettingsServerFailing, SettingsEditServer). A failed later page of the list (Show more) still renders nothing. A refused save on a provider's page redraws the stored values instead of what was typed. The web reads "Summary stopped" off the cancelled compression run; the server now marks the summary itself (`finish_reason` user_cancelled, as Mac and iOS read it), so the run lookup can go. Locked call settings draw a locked temperature only: the server's constraint table lists no unsupported settings yet. Unread marks live in each browser's storage, as the apps keep theirs per device, so a reply that lands while no tab is open isn't marked.
- **Context meter and cost warning (web, shipped 2026-11-27).** Boards CostMeter*, CostLabel*, CostSettings*, CostModel* and CostConversation; [clients/web.md](clients/web.md#context-meter-and-cost-warning) has the mechanics. Loose ends:
  - The warm tooltip follows PsmithKit, not the board. Board CostLabelStates prices the whole warm prompt at the cache-read rate ("1,040,000 input tokens at $0.50 per million (cache read)"), which doesn't add up to the amount beside it. `Forecast.Arithmetic` splits it the way `CostForecast.arithmetic(at:)` does: "980,000 cached tokens at $0.50 per million and 4,800 new at $6.25."
  - The label's timer trusts the browser's clock. The expiry is the server's time in Unix milliseconds, so a device a minute off flips a minute early or late. The next page load or transcript refresh corrects it.
  - A threshold changed in Settings reaches an open conversation on its next load or transcript refresh, not at once. Settings is its own page on the web, so there is no open composer to update from it; another tab waits.
  - A refused save on the model page brings back the cost warning as typed, but the page's other fields still redraw from the stored values (the provider page's old gap, same cause).
  - The label isn't drawn on a new conversation's draft page. There is no conversation to forecast yet.
  - The inspector's own meter (Context tab) still colors against the model's window and the warning level as before. Only the header control moved to the ring.
  - Boardcheck's pixel scores weren't run for the eleven new boards; we compared headless renders of the probes with the board renders by eye.
- **Web browser-test flake:** `TestBrowser_DeleteMessagesInPlace` sometimes finds Cancel on the delete strip didn't bring the row back, about one group run in ten, only under load. A click can land on a row a refresh is replacing; the timeline the test logs on failure should show which.

## iOS redesign

The iOS app is rebuilt to the "Psmith iOS redesign" canvas ([clients/ios-redesign/plan.md](clients/ios-redesign/plan.md)). What's left:

- **Not compared to the pixel.** These are system-drawn or need state tests can't set: the long-press and account menus, an open swipe lane, text selection handles and the edit menu, the read-aloud state, recent-photo thumbnails, and the parked scroll position. Liquid Glass refraction shifts the slot cards a little (Review, ReviewTruncated, Compress).
- **iOS 26 switches are 63×28; the boards draw 51×31.** Rows are padded to the boards' heights. Redraw the boards' switches next time they change.
- **Plugin fragment renderers** (choice list, cards, key-value) are PsmithUI's and still carry the old styling, because the Mac shares them. Restyle them for both platforms together.
- **Fixtures can't set the context-warning threshold or a live reply** (`PreferencesViewModel.preferences` and `StreamHub.activeConversationIDs` are private(set)), so Compress shows 90% where its board shows 86%, and ConversationInfo says "No warning set".
- **Glyphs are SF Symbols**; the boards' SVGs are stand-ins. Sizes and positions match, shapes don't.
- **Light mode on the Mac** is still undesigned (see "Mac main window rebuild").
- **E2E for elicitation and plugin fragments** waits on a fake model that calls tools (`cmd/demo-seed`).


- **25 Nov changes, built to the "Proposed 25 Nov" boards.** The composer's model is a label (tap focuses the field, touch and hold opens the picker), the picker keeps a Current group through a search, the compress card grows by its grabber, editing a message takes the screen, thinking shows while it happens, Info's warning line opens General, and the embedder screen deletes stored embeddings in place. Loose ends:
  - Live thinking has no end-to-end test. The fake model in `cmd/demo-seed` emits no thinking, so `ThinkingLive` is covered by its probe render and two event tests that read the open state. Revisit when the fake model can think.
  - Deleting stored embeddings has no end-to-end test on iOS for the same reason as the Mac: nothing is ever stored on the E2E server. `SettingsEventTests` press the real buttons against a held state.
  - The compress card's drag is tested as arithmetic on `ConversationUIState` and by an E2E test that taps the grabber and reads frames. Nothing drives a real finger drag on the grabber.
  - Select Text failed because the row's menu long-press (0.4s) beat the text view's own (0.5s). The menu gesture is now left off the row while its text is being selected. A real hold in the simulator selects a word and raises Copy (checked 26 Nov), but no test can do that: SwiftUI doesn't build these recognizers in the test host. The E2E test only checks that the text view appears, holds a selection and goes away. Not tried on a phone. Selection mode still shows the reply's markdown markers (`##`, `-`) as text.
  - `ConversationScreen` holds the title bar's clearance still within 2 points. With a short transcript (an SE-size screen under a tall compress card) the clearance and the bar's height chased each other by a point forever. The dead band stops it; the cause, a margin that depends on the bar it moves under, is still there.

- **27 Nov changes, built to the "Proposed 27 Nov" boards.** The context warning left the chat for a ring on the Info button, the composer carries a one-line cost label, General and the model page set the cost warning, and Info's Settings tab reads it out with links to both. Loose ends:
  - The cost label's wide form is chosen by pane width (560 points) or a regular size class. No test puts the app on an iPad or turns a phone on its side; the wide form is covered by a 600-point render read back with OCR.
  - The cost field in General saves after a 0.7 second pause, when the mode switches and when the page goes away. There is no Save button on the board and the decimal pad has no Return. A value typed and abandoned by killing the app inside the pause is lost.
  - `ConversationScreen.warningLevelOverride` and the `costLabelHooks` environment value exist for tests: `PreferencesViewModel.preferences` and the view model's fetched forecast can't be set without a server. The E2E suite covers the real ones.
  - The meter reads the warning level only. Nearing the model's own window no longer shows anywhere in the chat; Info's gauge still shows it.
  - The compress card still says how many tokens it will summarize. That is the card describing its own job, not a warning, so it stayed.
  - The E2E label test waits about fifteen real seconds for an aged cache to run out. `scripts/ios-e2e.sh` runs a small helper that moves a conversation's rows into the past, because the tests run in the simulator and can't reach Postgres.

## Mac Settings rebuild

The Settings window is built to the boards on the "Settings" page of the redesign canvas, every pane compared against its board offscreen and checked at 1052×600, 1440×900 and 1920×1200. The kit is `clients/psmithd-mac/PsmithMac/Settings/SettingsKit.swift`; its measurements are the boards' and change together with them. Where a board was wrong (a control the platform draws differently, data the server doesn't have), the board was corrected first.

- Light mode isn't designed. The Settings window forces dark appearance and the kit's colors are the boards' dark values. Needs boards before it needs code.
- Two states weren't compared against their boards because the test server has no data for them: a plugin's settings drilled into from a profile, and the import review. Both use only kit parts that were compared elsewhere.
- Disabling an inherited plugin on a child profile (the pipeline supports it) has no control yet, on the boards or in the app.
- The Accounts pane's sign-out test can't tell a working sign-out from a no-op without a server; it covers bookkeeping only.
- On a Mac with always-visible scroll bars, long panes lose about 15pt of width to the scroller. The boards assume overlay scrollers.

## Mac main window rebuild

The main window is built to the boards on the "Main window" page of the redesign canvas, with the same rules as Settings: no sheets, popovers, alerts or confirmation dialogs; Settings' controls, groups, banners and strips; every pixel ours, so a board and a capture compare. The window's own kit is `clients/psmithd-mac/PsmithMac/Main/MainKit.swift`. `BoardProbe` (in the Mac snapshot tests, run with `PSMITH_LIVE_PROBE` set) mounts the real list and reading pane with the boards' own content and writes offscreen captures; the shell, inspector tabs, composer slot, pages, message states, draft and offline states were compared at 1080×600, 1280×800 and 1680×1050. Where the app's established behavior differed (the markdown renderer's line and paragraph spacing, which iOS shares; the failed-reply header; the streaming label), the board was corrected to it.

- Light mode isn't designed. The main window forces dark appearance, as Settings does, and each theme shows its dark variant.
- Not compared pixel for pixel, for want of a way to reach the state offscreen: the row menu and account menu (native menus), searching, the in-place rename and delete strips (covered by event tests instead), attachments and the image page, elicitation, plugin fragments and the fork strip, text selection, and onboarding's three steps. All are built from parts compared elsewhere.
- The boards' icons are stand-ins for SF Symbols, so glyph ink differs by a point or two where the drawing does.
- The probe's screenshots are layer renders. ScreenCaptureKit captures (which would include the system's own drawing of the traffic lights and menus) failed with -3811 during the rebuild and weren't used.

## Mac

- The header model menu's "All Models…" is a native menu the harness can't open, so `PagesE2ETests` reaches the models page from the inspector's Model row, or sets the page directly.
- Settings E2E (`SettingsE2ETests`, `AccountsE2ETests`) can't reach anything behind an `SKPopup`: SwiftUI draws it as a native menu, and opening one runs menu tracking on the real screen. Untested end to end: General's context warning threshold and cache cap, a provider's model catalog, the embedder's type and dimension presets, speech's reused provider key, and the plugin select fields.
- Not covered by the Settings E2E: profile import (needs a file panel or a drop) and export (writes to the real Downloads folder), choosing a notes folder (file panel), the location switch (asks macOS for permission), and a plugin's per-profile settings page.

- **Cost warning and context meter (27 Nov boards), loose ends.** `clients/psmithd-mac/PsmithMac/CostWarningViews.swift`.
  - The cost label's tooltip is the system one; no test hovers. Tests read the help text off the accessibility tree.
  - The label re-reads the clock when the app comes to the front (`didBecomeActive`); no test posts that notification. The scheduled wake-up is tested both with a stub and end to end.
  - A model being added has no Cost warning group: the level is saved on the model's row, which doesn't exist until Add Model. Set it on the model's page afterwards.
  - Changing a model's price refetches open conversations' forecasts only when saved from this Mac's model page. A price changed elsewhere shows at the next fetch.
  - The Share row says "Up to 1,000%" where board CostGeneralShare says "1% to 100%": the server takes anything above 0 up to 1,000, and the row should not promise a refusal that doesn't come. Change the board or the server range if 100% is the intent.
  - General's footnote "Near a model's own limit the context shows in red whatever this is set to" is now true of the inspector's Context size card only. The header chip follows the warning level alone.
  - `cmd/demo-seed`'s fake model reports no cached tokens, so `CostWarningE2ETests` write a reply's usage with SQL. A keyword that makes it report cached tokens would let the test send the turn instead.

- The Mac e2e accessibility walk doesn't see a row's actions change after its state does (a pinned row still lists Pin until the window is rebuilt). VoiceOver itself wasn't checked; if it hears the stale actions too, the rows need a fix. Giving the row a new identity per pin state doesn't change what the walk sees, so that isn't the fix.

## Embeddings

- **Vector search is an exact scan.** `messages.embedding` is an untyped `vector` so each user can pick a dimension, and pgvector can't put an ANN index on that. The scan costs about 0.45 seconds per 50,000 vectors at 1536 dimensions. If a deployment outgrows it, add a partial expression index per dimension in use (`halfvec` above 2000) and a query per size. See "Why there is no ANN index" in [design/embeddings-and-search.md](design/embeddings-and-search.md).
- **The openai embedding driver doesn't send `dimensions`.** The configured dimension has to be the model's native length. text-embedding-3 models can shorten their output on request (1536 down to 512, say); sending the parameter would allow that, but Ollama and other compatible servers have to be checked first, since some reject fields they don't know.
- A model or dimension change clears the user's vectors that no longer match and the backfill worker re-embeds everything. A worker batch in flight with the old embedder can still land a few stale vectors after the clear, and the same goes for `DeleteStoredEmbeddings`. Search never reads a stale one. The next save clears them. Closing the race needs the worker's write to check the config it embedded under.
- After a user turns the embedder on, the worker can take up to a minute to notice. A user with pending messages and no embedder is set aside for `NoEmbedderRetry`, and saving a config invalidates the resolver cache but not the worker's skip list.
- On the web Embedder page the what-next card after a delete lives in the URL (`?cleared=N`), not on the server. Opening Remove without script from that state loads `?remove=1` and drops the question, and a hand-typed `?cleared=N` shows it with no delete behind it. Both buttons are harmless there (Re-embed sends nothing, Turn embedding off does what it says), so we left it.
- With `PSMITH_EMBEDDER` set and no saved row, the web page offers Delete stored embeddings but never asks what next: the question needs an enabled saved config. The worker re-embeds under the server default without saying so.
- **A refused reasoning summary is remembered per driver instance, and drivers are built per send.** An OpenAI account in an unverified organization pays one doomed request on every thinking send. Persist the refusal on the provider row (or cache it in `providerkit.Opener`) and clear it when the key changes.
- With `PSMITH_EMBEDDER` set, a user can't turn embedding off: a disabled row falls back to the server default. `worker_active` reports this honestly, but the switch in settings does nothing for that user.

## Main system priorities — what's not done yet

Ordered by impact on getting Psmith to a "useful for sustained personal chat" state. Refer to the categorized sections below for implementation detail.

### Architecture-flagship features not yet built

- **Stateful harness drivers** — shipped for Claude Code (`server/providers/claudecode` + `claudesdk/`) and Codex (`server/providers/codex` + `codexsdk/`), including the `SendMessage` stateful path. Live-verified end to end: two turns through `SendMessage` against the real `codex` binary, the second recalling the first from a session it was never re-sent. See the stateful-send-path section of [design/providers.md](design/providers.md). Still open: a `pi` driver, and the client affordances below.

### Nice-to-have

- **Search conversations and messages.** `ListConversations.title_query` ships a server-side `ILIKE '%q%'` against `conversations.title`. Extend to: full-text search across message content (probably `tsvector` + GIN on `messages.content`), with hits surfacing the matching message snippet alongside the conversation in the sidebar's Search mode. Today the Search pill only matches titles; users with thousands of conversations will need content search too.
- Multi-device per user (per-device key-pair pairing).

---

## iOS streaming — Phase 4

**Real iOS backgrounding past the ~30s suspend** is still deferred. `beginBackgroundTask` would buy the grace window; APNs silent push is the only path past that and is a non-starter without a hosted APNs story. Current behaviour: backgrounding for >30s during generation triggers a brief resubscribe-and-replay on return.

---

## Server architecture (assessment 2026-08-11)

Full findings and reasoning in [server-assessment.md](server-assessment.md). Ordered by what to do first; none is urgent today, the first three are what shows up as concurrency rises.

~~1. **`TouchSession` writes on every authenticated request** ~~ **Done** (`2136e93`): touches only when `last_used_at` is older than five minutes.
~~2. **Chunk persistence is one round-trip per chunk**~~ **Done** (`2136e93`): one UNNEST insert per flush.
~~3. **`SendMessage` resolves the profile four times**~~ **Done** (`c6c419a`): request-scoped `profileCache` installed at the top of the send.
~~4. **Provider open sequence copy-pasted six times**~~ **Done**: `server/providerkit` owns load / ownership / decrypt / build / assert.
~~5. **Attachment bytes re-read every turn**~~ **Done**: `storage.ReadCache` removes the repeated backend reads, and `providers.FileUploader` + `provider_files` stop the bytes crossing the wire on every send. Google implements the uploader; Anthropic and OpenAI both have Files APIs and can adopt the same interface, and keep inlining until they do.
~~6. **Decompose `SendMessage`**~~ **Done**: 669 → 280 lines across `prepareTurn` (resolve, writes nothing), `commitUserMessage` (the transaction, whole and visible) and `buildSendRequest` (the turn's shape). What remains in `SendMessage` is the tool-loop closures and the supervisor handoff, which are the parts that genuinely belong to starting a run.
~~7. Smaller items~~ **Done**: `stream_chunks.payload` is JSON (migration 00050); pool size is explicit (`PSMITH_DB_MAX_CONNS`, default 25); and the three unbounded reads are bounded. `ListStreamChunks` gained an upper bound plus paging, the two full-tree reads gained a cap with an explicit `truncated` flag on the response rather than a cursor. Every `row_limit` in the schema treats zero as unbounded, so an omitted field degrades to the old behaviour instead of silently returning nothing.

## Implementation gaps inside shipped code

### Drivers

- **`server/providers/anthropic` `citations_delta`** — silently dropped because no normalized chunk type exists for it yet. Narrow (only fires when Anthropic citations are attached); add a chunk slot when a use case lands.

- **`server/providers/openai` cross-shape thinking round-trip** — the persisted thinking shape only round-trips cleanly when it matches the Responses-API `ResponseReasoningItem`. Cross-shape thinking (e.g. assistant turn produced by Anthropic, then sent through OpenAI) is silently omitted on the way back in.

- **Thinking effort, the loose ends** — the level is one knob everywhere now (`ThinkingEffort` in `proto/psmith/v1/types.proto`), but three translations are approximate. Gemini 3 takes `thinkingLevel` (low/high, medium on 3.1) and only tolerates `thinkingBudget` for compatibility; the google driver still derives a budget, which needs per-model detection to fix. A level a model rejects (xhigh outside the newest OpenAI and xAI families) surfaces as a 400; the constraints table could carry the supported levels so the clients grey out the rest. And the stateful drivers (Codex, Claude Code) ignore the setting entirely, though Codex's app-server has a reasoning-effort config it could carry.

- **Stream heartbeats** — drivers drop keepalive frames on the floor (empty Chat Completions deltas, `response.created` / `response.in_progress` on Responses), so the supervisor's first-chunk and idle timers cannot tell a working upstream from a wedged one and both had to grow to five minutes for reasoning models (`server/stream/send_retry.go`). A heartbeat chunk type that resets those timers without being persisted or fanned out would let the budgets tighten again, and fanning it out would keep the client's ten-minute transport window alive through a long think. Not done because xAI's docs suggest nothing arrives at all during reasoning, so the budget was the fix that had to land either way.

### History builder

- **`server/history` coalesces adjacent assistant turns, not user turns.** `coalesceAssistants` runs at the end of `Build`. Assistant-only is deliberate: `role=context` rewrites to wire user and always precedes a real user message, and a reconstructed tool-result turn is followed by whatever the user said next, so consecutive user turns are a normal shape compaction depends on. Neither case is an error anyway — Anthropic's docs say consecutive same-role turns "will be combined into a single turn" — so this is determinism rather than a fix: doing it ourselves keeps the bytes identical on every rebuild instead of depending on a join that is undocumented for two of the three drivers.

- **`server/history`** — cross-provider thinking is **omitted entirely** when destination ≠ producer. The architecture doc's "Thinking handling" section spec'd "render to plain text and inject into content" for this case. Deferred until tool use lands so we don't have to redo it. Code comment in `history.go` references this.

### Conversations / SendMessage

- **Stateful provider sends** — shipped. `SendMessage` branches on `StatefulProvider`, resolves the branch's handle by walking to the nearest ancestor carrying one (`NearestHarnessHandle`), opens a session when there is none, and sends one message via `history.Params.LatestOnly`. Handles land on `messages.harness_handle` at materialization, which is what makes forking work. Open follow-ups:
  - ~~No client affordances yet.~~ Shipped. `Conversation.harness` carries the binding on the detail reads; `ConversationViewModel` derives the affordances once for Mac and iOS, `harnessVM` does the same for web. Attach controls disappear, the model picker filters to the bound provider with a notice, and a card in conversation settings explains all three constraints together.
  - **Attachments to a harness.** Refused outright today, with the control hidden and the paste path guarded. Both CLIs can read a file given a path, so the shape would be: materialize the blob to a temp file and reference it in the message. Needs a lifetime story for the temp file and interacts with the read-only sandbox pin.
  - **Editing an assistant turn drifts.** "Save and resend" on an edited assistant forks from a handle naming the state that contains the *original* text. Psmith's history and the harness's disagree from that point. No fix short of a harness that accepts a transcript.
  - **A `pi` driver.** `pi --fork` is native and records `parentSession`, so it fits the same contract. Not started.

### Drivers not yet built

- **`claude-code-subprocess` driver** — shipped (`server/providers/claudecode`, engine in `claudesdk/`). One CLI invocation per turn, `--resume` + `--fork-session` on every send so handles are immutable per-turn snapshots (plain `--resume` appends to a shared linear transcript — verified against the CLI — so forking is what makes branching work). The StatefulProvider contract was finalized alongside: `SessionConfig` at StartSession, per-turn handles via `ChunkSessionHandle`. Still open: the CLI exposes no sampling knobs, so CallSettings passes through empty.
- **`codex-app-server` driver** — shipped (`server/providers/codex`, engine in `codexsdk/`). One long-lived `codex app-server` process speaking JSON-RPC over stdio. `SendInSession` always forks (`thread/fork` with `lastTurnId`) and never resumes, so handles stay immutable per-turn snapshots. Sandbox pinned read-only and approval policy pinned to never: the operator's own config is tuned for a file-editing agent, and a chat turn has nobody to answer an approval request, which hangs the turn until it times out. `pmenglund/codex-sdk-go` was evaluated and rejected as a dependency (pins 0.147.0 against the installed 0.144.1, with major/minor enforcement).

---

## Council mode (shipped — `plugins/council`)

Design in [design/council.md](design/council.md). Built: roster, deterministic
round-robin router, model-backed moderator behind the same interface, frozen
directions, per-hop token caps, continue, persona attribution and rails on both
clients, per-theme persona palettes.

Left deliberately:

- **Speculative moderation.** The moderator is a serial round-trip in front of every hop. Running it when the previous hop terminates would hide that behind the user's tap, at the cost of a call for every abandoned discussion. Only worth it if the serial version grates in practice.
- **Gemini consecutive same-role behaviour is unverified.** Anthropic documents combining; Gemini's docs are silent and we have not tested it. `history.coalesceAssistants` makes it moot for assistant turns.

## Strategic deferrals

Recorded here for grep-ability; the canonical discussion lives in the relevant design docs under [design/](README.md#design):

- **Resource sharing model** — v1 is per-user-only. Add `visibility = {private, shared}` on `user_model_providers` when a second user actually exists.
- **Encryption Tier B** — per-user keys derived from the password (envelope wrapping). Tier A (column at rest via `server/crypto`) is shipped on `user_model_providers.config_encrypted` and `user_langfuse_config.secret_key_encrypted`; Tier B is the next step if the threat model grows past "operator with logical DB access shouldn't see plaintext."
- **Dynamic plugins** — the reason `pluginapi` and `pluginapi/host` were split out of `plugins` and each plugin got its own package. The intended shape is activate-by-config with hot-swap into a running server, plus a core-versus-optional split (mcp and basic_grounding always on, the rest opt-in). `plugins/all` is a blank-import placeholder that preserves compile-time registration until then, and the registry is still a package global; making it an instance is probably right for per-user plugins but is the same conversation.

  **Parked, not blocked.** Surveyed 2026-07-28 and deliberately not started. Four findings, so nobody re-derives them:

  - **MCP is already the dynamic plugin system for tools.** Anyone wanting a dynamically loaded tool writes an MCP server today, and `plugins/mcp` already does subprocess supervision, pooling, idle reaping and per-call timeouts. So the marginal value of go-plugin is the *non-tool* capabilities only, which is a much smaller prize than it first looks.
  - **Put the process boundary at the `Pipeline` fan-out, not at the plugin method.** `TransformHistoryMessage` runs once per message in the prefix (`server/history/history.go:360`), and `TransformForDisplay` + `RenderContent` run once per message per fetch inside the `ListMessages` page loop (`server/conversations/service.go:1143`). Each `Pipeline` method iterates plugins internally, so proxying at the method level makes these messages × plugins round trips per send. Batching at the Pipeline level makes it one, and makes cost independent of conversation length. This is baked into the wire contract permanently, so it is the decision to get right first.
  - **`ChunkTransformer` is declared, capability-reported, and never wired.** There is no per-chunk plugin call anywhere in `server/stream/`. The one interface that would rule out out-of-process plugins does not exist yet, so it can be designed for the boundary (batched or streaming) rather than against it.
  - **`hashicorp/go-plugin` costs 13 modules**, of which grpc 1.61 and `genproto/googleapis/rpc` are new to a repo that is pure connectrpc. Its real advantage is not the transport but the bidirectional broker: `pluginapi/host`'s shims (`PluginStateStore`, `Searcher`, `DeviceToolBroker`, `ProviderResolver`) all have to be callable *from* the plugin, and hand-rolling that over the `plugins/mcp` stdio JSON-RPC pattern is the part that would actually cost time.

  If this restarts, the narrow first cut is the once-per-send capabilities plus `ExecuteTool`, leaving history and display transforms in-process until something pulls on them. Less wire surface to commit to forever.

---

## MCP server (v1 shipped — `server/mcpserver`)

Exposes a curated subset of the Connect RPCs as MCP tools at `/mcp`,
served over Streamable HTTP, JSON-only responses. Bearer-token auth
shared with the Connect surface. Tools: `list_profiles`,
`get_profile`, `create_profile`, `update_profile`,
`registered_plugins`, `get_profile_plugins`, `set_profile_plugins`,
`list_providers`, `list_models`, `list_provider_types`,
`list_provider_templates`, `discover_models`, `enable_models`,
`toggle_user_model_favorite`, `test_user_model_provider`,
`list_conversations`, `get_conversation`, `list_messages`. Plus the
`inproc` MCP transport on the client side so the seeded
`Psmith Manager` profile dispatches to the local server with no port
and no token.

Deferred:
- **Elicitation over HTTP transport** — inproc elicitation shipped
  (see below). HTTP-transport elicitation would need SSE response
  framing on the server-initiated request + a paired POST channel
  for client responses. Defer until a concrete remote-MCP case
  needs it; the secrets use case is inproc-only.
- **Conversation write tools** — `send_message`, `compact`,
  `delete_conversation` etc. all live on `ConversationsService` but
  aren't exposed yet. `send_message` in particular is a streaming
  RPC and needs a different mapping (probably accumulate the full
  response server-side and return when complete, since MCP tools
  are request/response).
- **Destructive write tools** — `disable_models`, `delete_profile`,
  `update_user_model` (settings clears) etc. all need elicitation
  gating before exposure. Defer until elicitation lands.

## Elicitation (inproc shipped — `server/elicit` + the broker)

MCP elicitation lets a server tool request additional input from the
user mid-call without that input ever entering LLM context. Psmith
ships the inproc-transport flavour today:

* `server/elicit` holds the protocol types (`Request`, `Response`,
  `Client` interface, ctx helpers). Lives in its own package so both
  `mcpserver` (publishes the `ctx.Elicit` hook to tool fns) and
  `server/conversations` (provides the broker implementation) can
  import without creating a cycle.
* `server/conversations.elicitBroker` routes responses: tools
  block on a channel; the user-facing endpoint writes into it. 5-minute
  timeout per request.
* `providers.ChunkElicit` is the new stream chunk type the tool loop
  emits before blocking; flows through the supervisor → client like
  any other chunk.
* `POST /conversations/{id}/elicitations/{eid}/respond` is the
  user-facing endpoint. Same Bearer-token auth as the Connect surface;
  ownership-checked against the conversation row.
* `ElicitSheet` (PsmithUI) renders a JSON-Schema-driven form. Handles
  string / boolean / integer fields; string + `format: password`
  renders as a SecureField (the secrets use case).
* `ElicitationsRepository` (PsmithKit) POSTs the response.
* Mac + iOS conversation views mount the sheet via `.sheet(item:)`
  bound to the first pending elicit on the active stream.

First tool using it: `create_user_model_provider` — Psmith Manager can
add a provider end-to-end without the API key ever entering chat
content, the model's context, or DB-persisted message rows. The
secret flows user → client UI → POST → tool's local stack frame →
provider config encryption → discarded.

Deferred:
- **Elicitation over HTTP transport** — needs SSE response framing
  on server-initiated requests + a paired POST channel for client
  responses. Inproc is sufficient for Psmith's own assistant
  (Psmith Manager via local `/mcp`); remote MCP clients calling
  Elicit get `elicit.ErrUnsupported` and can degrade gracefully.
- **Schema renderer coverage** — v1 handles flat objects with
  string/boolean/integer properties + the `password` format hint.
  Arrays, nested objects, enums, number ranges all fall through to
  text inputs. Expand the schema-renderer as new tools need it.

## Welcome message + onboarding (v1 shipped)

Profiles gain a `welcome_message` field. When non-null, a real
assistant message is inserted at conversation-create time (role=
assistant, is_welcome=true) — included in wire history sent to the
LLM so the model knows what greeting it opened with. Clients render
the message normally; first open in an app session plays a token-
chunked fake-stream reveal (`WelcomeReveal` in PsmithUI), subsequent
opens render statically.

Seed file format extended with YAML-style frontmatter so a single
`.md` template can carry both `welcome_message` and the system
message body. Tiny custom parser (`server/profiles/seed_format.go`,
~30 LOC) handles single-line scalars and `|` block scalars — enough
for the current use case without pulling in yaml.v3. New seed
templates inherit through the backfill path that already runs on
every startup; existing seeded profiles whose welcome_message is
NULL get the template's welcome applied without overwriting any
user customization.

Onboarding gate: when the signed-in user has zero providers or zero
enabled models, `OnboardingView` takes the full app surface and
walks them through pick-template → enter-key → discover → enable
inline. As soon as the state condition flips (live, observed via
@Environment), the gate lifts and the normal app shell renders.
Shared SwiftUI view in PsmithUI; both platforms render the same
flow.

Important fix folded in: the stream supervisor's detached run
context now carries the authenticated user through, so inproc MCP
tool calls (Psmith Manager's `mcp` plugin → local /mcp surface)
resolve identity correctly during background tool dispatch.

## System profiles + capability enforcement (v1 shipped)

Two seeded profiles materialize on first login (Personal Assistant +
Psmith Manager). Backed by `users.system_profiles_seeded`; idempotent;
the user can edit, rename, or delete them like any other profile —
deleted ones don't resurrect on next login. Templates live in
`server/profiles/seeds/*.md`.

Plugin model-capability requirements: `plugins.CapabilityRequirer`
declares what a plugin needs from the conversation's model
(`tool_use`, `vision`, `generates_images`, etc.). Auto-derives
`tool_use` from any plugin implementing `ToolProvider`. Exposed on the
proto as `Profile.required_model_capabilities` (union across the
effective pipeline) and `PluginType.required_model_capabilities`
(per-plugin). `SendMessage` validates the resolved model satisfies
the profile's union and returns `FailedPrecondition` with the
missing-cap names when it doesn't.

UI capability filter — Mac + iOS conversation model pickers now grey
out and disable models that don't satisfy the active profile's
`required_model_capabilities`, with a "needs: tool_use, vision"
caption on each disabled row. The active profile's caps load via a
parallel `GetProfile` inside `loadAvailableModels` so the filter is
ready by the time the picker first renders.

Deferred:
- **Profile form picker filter** — the three model-picker slots in
  the profile form (default / compression / title) don't filter yet.
  Tricky because the relevant requirements are derived from the
  profile-being-edited's plugin pipeline, which lives in local form
  state until save. Either compute caps from the local-state plugins
  (more code) or skip filtering during edit and rely on the
  conversation-level filter to catch mismatches at send time.
- **Profile-level explicit cap requirements** — today only plugin-
  derived requirements flow through. A profile that wants vision
  even with a plugin-free pipeline ("always pick a vision-capable
  model") would need an explicit field on Profile. Smaller backend
  + meaningful UI work; defer until a concrete use case shows up.

## Smaller items

- **Connect server-streaming via raw curl** doesn't pretty-print — Connect's wire format isn't plain newline-delimited JSON. For terminal smoke testing, write a small `clarkctl` helper or use `buf curl` to subscribe to streams.
- **`PSMITH_CATALOG_REFRESH_INTERVAL` smoke-tested only at "0" (disabled).** Periodic refresh path not exercised in tests.
- **`ListProviderTypes` `display_name`** — currently humanized via `humanizeName`. Could come from driver metadata if drivers exposed a `DisplayName()` method.
- **`ListProviderTypes` `config_schema`** — empty bytes for v1; UI hardcodes config forms. JSON Schema generation per-driver is a future ergonomic win.
- **Unit-tested `server/store` queries** — no direct tests of the sqlc-generated layer (covered transitively by every service test).
- **`messages.raw_content` is dormant** — in the schema since 00001, plumbed through the proto, never written. Superseded by the `message_headers`/`message_trailers` envelope design (00041): content stays the user's words, plugin contributions live beside it. Dropping the column needs a proto-field deprecation pass; not urgent.
- **Legacy grounding rows** — messages written before 00041 carry the `<grounding>` block inline in `content`; basic_grounding's DisplayTransformer strip stays wired for them (display is clean, but editing such a row still shows the block, and its TTS/embedding text includes it). A one-shot backfill migration (split block out of content into message_headers) would let the strip retire; skipped for now.
- **Web conversation settings: JSON-oneof call-settings editors not built** (`server/web/convsettings.go`). The Call settings tab covers the scalar/tri-state knobs (temperature, top_p, max output, top_k, stop sequences, thinking, explicit cache, include-thinking-in-history) plus per-provider scalar extras (Anthropic prompt-cache, OpenAI seed/penalties/parallel-tools, Google candidate count). Skipped: OpenAI `response_format` (text/json-object/json-schema oneof) and `logit_bias`, Anthropic `cache_ttl`, and Google `safety_settings`/`response_schema`. Add these as JSON/structured editors when a user needs them; iOS has them in `CallSettingsForm`.
- ~~**`CompressionSummaryCard` still uses `.contextMenu` on iOS**~~ **Done**: it bit. A fresh summary card didn't render until the conversation was re-entered. The card's `.contextMenu` is macOS-only now and the iOS transcript gives it the action menu.
- **Expanded thinking/tool-call disclosure text keeps `.textSelection(.enabled)`** (`ThinkingDisclosure`/`ToolCallDisclosure`). A long-press that starts inside that text opens the selection menu, not the message action menu — deliberate for now (selection is useful there and the menu is reachable from the message body); revisit if it reads as inconsistent.
- **Mac redesign, direction A, 2026-11-06.** The conversation window is now a docked list grouped by date with its own search field, filters and context menus (it lives in the split view's middle column: macOS 26 floats a sidebar column as an inset glass panel and has no switch to dock it); the title drawn in a solid band at the top of the reading pane (the system title would sit over the list in that layout); a model menu and context gauge in the toolbar; and an inspector (Context with the run charts, Settings as a summary with the full form in a sheet, Plugins). Compression and the full model catalog are sheets; a new conversation starts on a profile-card screen; Settings is its own window. The page swaps (Contexts, Compact, Settings, model picker) are gone. Native `Menu`, `Picker(.menu)` and `.contextMenu` are back in use: the "renders empty / black box on macOS 26" behavior the old comments describe came from the window setup pass resizing menu windows, fixed with `WindowChromeTests`. Still to verify in the running app, since offscreen captures can't show it: menus and context menus drawing correctly, the glass toolbar groups, and the sidebar's hard scroll edge under the account row. `ContextListPane` is no longer reachable and can go once the inspector's contexts list covers renaming. Mockups: https://claude.ai/artifact/FHDBjbnRx9nP2cefiYuYQ4
- **Offscreen captures can't show glass, materials, or Settings' split columns.** The snapshot harness and `LiveProbe` render outside the window server, so Liquid Glass, `.regularMaterial`, the sidebar's glass plate, and the HSplitView columns in Settings come out white or missing. The settings baselines have been mostly white for months for this reason, not because the panes are. `LiveProbe` works around the worst of it (backdrop and pocket layers hidden, columns drawn directly); judge those surfaces in the running app.
- **Mac settings audit, 2026-11-06.** Fixed: plugin settings seeding defaults over a config that hadn't loaded and writing them on view; conversation plugin overrides replaced by an empty list when their fetch failed (shared view model, iOS too); a quick exit from conversation settings saving an unseeded draft; profile saves on both clients erasing `include_thinking_in_history`; a failed profile-plugins load reading as "no plugins" and detaching them on save; a slow provider fetch landing on a newer selection; Langfuse, Embedder and Speech spinning forever on a failed load; provider defaults reverting another device's change or dropping a failed save silently; Cost totals from a superseded range. Pinned by `SettingsWriteSafetyTests`. Open: `MCPServersView` jumps the selection back to a server whose save was in flight when the user picked another one (navigation only, no data at risk).
- **`ProvidersViewModel.load()` is sequential per provider** — one `get(id:)` per provider, then `loadTemplates()`, all awaited in series. Now bounded (30s unary transport) but a many-provider account on a slow link still serializes; the Mac splash no longer waits on it (3s fallthrough) so it's latency, not a hang. Parallelize with a task group if it ever bites.
- **95 of 101 repository calls have no per-call timeout.** They're now bounded by the unary transport (30s request / 60s resource, `RPCTimeouts`), which is the systemic fix; the six bespoke `withRPCTimeout` wrappers stay because they're tighter on the launch-critical path. Adding more per-call wrappers is only worth it where 30s is too generous to show a user.
- **`server/stream` tests flake under concurrent load.** Passes reliably on its own (3/3), but running the full suite — or even just alongside `server/conversations` — fails a *different* test each time (`TestIdleTimeout_FinalizesAsErrored`, `TestCancel_InFlight_MaterializesPartial`, ...), with `closed pool` and `context canceled` errors in the log. These are wall-clock-sensitive stream tests racing pgtestdb pool teardown when many packages share the database concurrently. Pre-existing and unrelated to any one change; it makes `go test ./...` untrustworthy as a green/red signal, which is the real cost. Likely fixes: give the timing tests injectable clocks rather than real sleeps, or serialize the package with `-p 1`.
- **Game master — remaining durability.** Landed: compaction/manual-context state carry, optimistic concurrency via `expected_state_version`, a one-commit-per-send guard, and ephemeral turn-context injection. Still open: prepared-then-committed transitions with an idempotency key `(plugin_name, conversation_id, tool_call_id)` — needs the tool-call id threaded into dispatch (`server/conversations/tool_loop.go:221` has `c.ID` but does not pass it) — and a transitions ledger for replay/debugging. Today a tool that mutates state followed by a generation failure leaves the turn bound to no message; the next turn's ancestor walk absorbs it by replaying from the previous snapshot, which is safe but silently loses a turn.
- **Game master — remaining depth.** Landed: concurrent clocks and off-menu actions with priced confirmation. Still open: multi-stage situations that branch within themselves, delayed/conditional effects keyed to a state predicate rather than a countdown, policies and projects, factions and characters with loyalty separate from power, turn capacity forcing triage, and soft-failure endings. Presentation still reuses `key_value`/`choice_list`, so odds and clocks ride in label strings; bespoke `game_status`/`game_choices` components would give odds a two-column layout and clocks a progress treatment (one new `*Renderer.swift` plus a case in `FragmentView.bodyFor` — no proto change).
- **Web model picker has no provider logos.** iOS shows a `ProviderLogo` per group header; the web picker uses the provider label text. The marks are in the web client now (`server/web/assets/logos`, drawn by `provMark` on the provider list, the Add provider tiles and first-run setup). The model picker, the composer's model label, the inspector and the profile model fields have no tile to swap, so a mark there is a new element and needs a board. Same for the Mac Usage pane, whose provider rows are text only.

- **Anthropic SDK upgrade for native `ttl` field.** The `AnthropicExtras.cache_ttl` follow-up shipped the 1-hour TTL via the SDK's `metadata.SetExtraFields` escape hatch (anthropic-sdk-go v1.4 doesn't expose `ttl` on the non-beta `CacheControlEphemeralParam` directly — the beta path does). The escape hatch produces the correct wire payload (`"cache_control":{"type":"ephemeral","ttl":"1h"}`), but it's brittle: if the SDK adds a typed `TTL` field in a later release, the marshalling could double-emit or conflict. Drop the `SetExtraFields` call in `server/providers/anthropic/send.go::applyAutoCacheControl` once the SDK exposes a typed `TTL` field, or alternatively switch the driver to the `betamessage` API (which already has `BetaCacheControlEphemeralTTL`).

- **Speech (TTS) — v1 shipped 2026-07-08; deferred pieces** ([design/speech.md](design/speech.md)):
  - **Web read-aloud UI** (Mac shipped 2026-07-10: settings pane, hover speaker, auto-speak). The web needs a cookie-authed `/tts` fetch + MediaSource playback.
  - **Live tee (`GET /tts?run_id`)** — speak-as-it-streams; v2 in the design doc.
  - **WS drivers** (Grok WS, ElevenLabs stream-input, Cartesia) behind the same `Synthesizer` interface.
  - **Voice resolution chain** (conversation > profile > user) + multi-voice conversations.
  - **Standalone-key cost attribution** — `cost_events.provider_id` is a FK to `user_model_providers`, so synthesis with a standalone key (no `provider_ref`) skips the ledger. Fine while credential-reuse is the recommended path; revisit if ElevenLabs (never a chat provider) lands.

- ~~Mac profile editor lacks welcome-message editing~~ — added in the 2026-07-10 parity sweep (Prompt section row + clear handling).

- ~~Mac SnapshotHarness broken on HEAD~~ — fixed in the 2026-07-10 Mac parity sweep (StreamHub.seedForPreview seam); baselines re-recorded, 83 snapshots green.

- **Perf follow-ups after the structure-only tree + token-count cache round.** Candidates not yet taken: `ListConversations` per-row aggregates at large conversation counts (the sidebar loads all rows in one page), server-side caching for `CountContextTokens` (client cache only helps repeat opens on one device), and paging `ListMessages` chain mode if conversations grow past ~1k messages (the scroll architecture already mounts a tail window; the fetch is the remaining full-history cost, ~3MB at 200×800w).

- **Inverted (bottom-anchored) transcript list — SHIPPED 2026-07-21 (iOS); stack went EAGER 2026-07-21.** The flipped list landed: newest message at content offset 0, entry/pill/deletes exact by construction, send pinned at the rest edge under a runway + stream clip, one exact id-solve at terminal. Both deterministic entry-park repros (fresh-install Scroll XL cold entry; pop-back from Contexts on a 5-message context) verified green, and a full send/stream/terminal cycle verified motionless at 236 messages. The LazyVStack was then replaced with an eager VStack after a device recording caught freshly realized rows rendering upside-down mid-fling for 400ms+ (the per-row un-flip is a CALayer transform on the context-menu portal container and lags async lazy realization; full mechanism + hierarchy-dump evidence in [clients/chat-scroll.md](clients/chat-scroll.md)). Eager rendering also retires the estimate-error class outright — every offset is now a laid-out fact. **Watch on device**: entry feel and memory for monster transcripts (sim: the 200×800w + 180KB-summary fixture paints inside the push animation; RSS ~470MB after — sim-inflated but worth a device check). Fallback if entry regresses on device: eager-head/lazy-tail hybrid, reopening the race only for deep history. Remaining polish, deliberately deferred: (a) the scroll-to-bottom pill sometimes shows during a parked stream at the rest edge (cosmetic — tapping it is exact and harmless); (b) a reader parked in OLD history when a new message lands shifts by the new row's height (growth at the origin side moves origin-measured offsets; chat-standard behavior, accepted for v1); (c) the iOS 26 scroll-edge-fade regression on inverted scroll views (FB20540755) is worked around with a hand-rolled gradient — revisit when Apple fixes the extent math; (d) **long-press LIFT flashes the row upside-down** (user-reported): the context-menu lift animation snapshots the row's backing view, which carries the flip transform — the explicit `preview:` closures fix the post-lift preview but SwiftUI exposes no hook for the lift's own targeted preview. The durable fix is hosting each row in a UIKit container whose INNER view renders upright (layer transform on the outer), so the interaction snapshots clean pixels — pairs naturally with any future UIKit-hosted-row work; not worth the surgery for a sub-second flash alone. (e) Top-of-context affordance settled 2026-07-22 after two device failures: the tappable fade band never received hardware taps (the nav bar owns that touch band) while silently blocking scroll/long-press over the transcript, and the edge-solve jumped the wrong way. Now: the toolbar TITLE button runs an exact id-solve to the oldest row; the fade gradient is hit-test-disabled visual chrome; `StatusBarTapBridge` remains a device-only bonus path.

- **Cross-client sync follow-ups.** Shipped through 2026-07-22: ConversationChanged from every conversation mutation path; ProviderChanged from every provider/model mutation (clients reload the provider list on receipt); debounced list refresh + staleness-checked open-conversation refresh; the viewed-conversation fast path (ConversationChanged + no local stream → scoped ListActiveRuns → adopt, so another client's just-started run streams within a beat); events-stream `kick()` on login and platform foregrounding plus healthy-connection backoff reset (a stream that died during a suspend no longer waits out up to 30s of accumulated backoff); connect/disconnect logging under the `Sync` os_log category. Still deferred: (a) non-provider settings surfaces (embedder, Langfuse, speech) push no events — screen re-entry covers them; (b) the web client has no event consumer (tracked as its own task); (c) the events bus remains in-memory/no-replay by design — clients reconcile on foreground, which is the accepted recovery story.

- **Server perf follow-ups from the 2026-07-21 audit — shipped.** `messages(parent_id)` index for the stitch-delete reparent; `GetContextLeafMessage` NOT IN → NOT EXISTS; `history.Build` walks O(chain) via `ListMessageChainForHistory` in BOTH modes (explicit leaf, and leafless via a capped `ListContextLeafIDs` probe that preserves the empty/ambiguous contract); `ListContextsByConversation` aggregates via laterals; stream terminals fetch ONE message instead of two full-chain transfers per turn; `resolveParent`'s fallback and the per-turn auto-title check use LIMIT-capped queries instead of listing the whole context (embeddings included) to take a tail element or count to two. `ListMessagesByContext` now serves only the `full_tree` ListMessages mode, which no production client uses (chain mode — the conversation-open path — was already column-pruned via the ancestor-chain CTE); if full_tree ever gets a real consumer, prune its embedding columns then.

- ~~**Port the iOS chat-scroll architecture to Mac.**~~ Done 2026-11-06, as follow-then-park on an eager, NOT inverted, stack; see the Mac section of [clients/chat-scroll.md](clients/chat-scroll.md). Pinned by `TranscriptScrollTests`.

- **Tiered-pricing editor UI.** The db + server + cost engine for context-size-tiered pricing shipped 2026-07-22 (`user_models.pricing_tiers`, `ModelPricing.tiers`, tier-aware `buildUsageParams`; the whole request prices at the highest tier whose threshold the prompt exceeds, nil subfields inherit base columns). The catalog (models.dev) carries no tiers, so rows are user-maintained — but no client FORM edits them yet: the proto round-trips through UpdateUserModel/AddManualModel, so the iOS/Mac model edit forms need a tier-list section when it itches. Until then tiers are settable via the API.

- **MCP registry follow-ups.** (1) Done 2026-07-22: the generic entry now reads "Custom MCP server (advanced)" in every picker. (2) Client/web edit forms only support keep-or-replace for env/headers (blank keeps); clearing a stored secret requires the RPC's present-but-empty contract, which no form exposes — delete/re-register covers it for now. (3) Registry changes don't publish a live-update event; other clients see new pseudo-plugins on their next ListPluginTypes call.

- **Special-role editability + pending-compression gating — shipped 2026-07-21.** The editability matrix is now uniform: every role's CONTENT is editable via the standard affordance (long-press context menu on iOS, right-click/hover on Mac), role flips stay user↔assistant only (pickers and Save-and-Resend hide for framing roles, which the server rejects flips on anyway). Mac gained system/context editing to match iOS; the compression card's special inline "Edit…" is gone in favor of its standard context menu (Edit / Copy / Delete). Pending-compression gating: while a clean summary awaits review, all three clients swap the composer for `CompressionReviewBar` (Delete / Confirm — actions moved OUT of the card), and the compact button disables (iOS gained the gate; Mac already had it; web's Compact page doubles as the review surface). Web also gained `POST /c/{id}/message/{mid}/delete`.

- **Compaction continuation residuals.** The truncated-summary badge shipped 2026-07-22 (card + review bar + web compact page read `finish_reason`; see [design/compression.md](design/compression.md)). Consciously skipped: a `stream_runs.finish_reason` column — derivable by joining `result_message_id` to the message row, so no schema duplication until a consumer needs it hot. Still open: if continuation legs ever hit the consume loop's 60s idle timeout on cold giant transcripts, consider a leg-boundary-aware idle allowance.

- **ContextListView snapshot harness renders a stale/partial frame.** Found while shipping the cache-savings chip (2026-07-22): the recorded `withCumulativeCosts` baseline neither reflects code edits to `ContextRow.metadataStrip` (even an unconditional text change failed to appear after an `rm -rf .build` full rebuild) nor renders the active row or the section label. Other suites in the same run (ConversationView, SettingsView) pick up edits normally. The billed·saved chip is therefore code-reviewed + server-tested but not pixel-pinned; debug the harness's pane wiring for this suite when next in there.

---

## Plugin hook ideas

Captured after surveying the `pluginapi` capability set. Two entries that lived here as designs have since shipped; both are documented in [design/plugins.md](design/plugins.md), and where the shipped shape diverged from the sketch it is worth knowing why.

**`PreSendContextInjector` shipped as `TurnContextInjector`.** The sketch returned `[]providers.WireMessage` spliced in before the user turn. The shipped shape returns one text block and takes a `TurnInfo` carrying conversation, context and leaf-message ids, which is what makes injection fork-aware. Two things the sketch had not worked out: the block must land at the head rather than the system slot, or it invalidates Anthropic's cached prefix every turn, and the injector needs the same host-capability decoration tool dispatch gets, or a stateful injector has no way to read anything.

**`ContentRenderer` shipped roughly as sketched**, including the `Message.ui_fragments` wire field and the initial component set. Two of the three open questions resolved differently than the sketch guessed. Rendering is read-time only (`server/conversations/convert.go`), not read-time plus materialization, so adding a renderer plugin retroactively improves old messages and nothing is frozen at write. And the components live in `PsmithUI` rather than the Mac target, so iOS and Mac share them. The third resolved as predicted: DisplayTransformer stays alongside ContentRenderer rather than being deprecated, because a regex strip should not have to learn the parts model.

- **Profile lookups beyond the loaded pages** (`PsmithKit` ConversationsModel/ProfilesViewModel) — clients page profiles at 100/page, and chain-name/grouping lookups only see loaded pages. Under 100 profiles (everyone today) behavior is identical to pre-paging; above that, conversation rows for profiles on unloaded pages fall back to their placeholder until the profiles list is scrolled. Revisit with a by-id profile hydration if it ever bites.


### Considered, deferred until a real use case lands

- **`ToolMiddleware`** (wrap `ExecuteTool` for validation/logging/rate-limiting). No current need; revisit when an audit-style tool plugin is requested.
- **`CompressionTransformer`** (pre/post compression hooks). Per-profile guide + provider/model knobs already cover the customization users actually ask for.
- **`HealthCheck`** (declare readiness; UI shows "warming up / unhealthy"). Required-field warning chip already covers the most common "missing API key" case.
- **`ProviderRequestMutator`** (tweak `SendRequest` per-call). Overlaps heavily with the resolved CallSettings layer; a plugin that wants dynamic temperature is doing something exotic.
- **`StreamCancelHook`** (notify on cancel). Becomes useful when a long-running tool plugin (e.g. shell-execution) lands; design with the real use case in hand.
- **`ConversationLifecycleHook`** (created/deleted). Narrow use cases; `MessageLifecycleHook` covers most of what people want here.
- **`TitleGenerator`** (pluginify auto-titling). Current Apple-Foundation + cloud-model + per-profile-guide path is already configurable; haven't hit the wall.

---

## Cost forecast (server and PsmithKit shipped 2026-11-27)

Design in [titles-cost-observability.md](design/titles-cost-observability.md#cost-forecast). Loose ends:

- **No off switch.** The threshold has a mode, a percent and an amount, and none of them means "never warn". A fixed amount nobody reaches does the job today. Add a third mode if anyone asks.
- **The token estimate counts no draft.** `server/conversations/cost_forecast.go` prices the stored history. The message being typed, and its attachments, are not in it. A pasted 50-page document shows up in the forecast only after it is sent.
- **Tool turns read the cache up to one request late.** `lastRequestTime` uses the reply's timestamp when the turn called tools, because only the run's first request time is stored. Stamping the last provider request on `stream_runs` fixes it.
- **A Gemini explicit cache is priced as if it covered the whole last prompt.** It covers the prefix it was created from; turns since then are uncached input. The warm figure reads a little low on long-lived caches. Storage cost is not counted at all.
- **Recorded cost bills 1-hour Anthropic writes at the 5-minute rate.** `server/stream/consume.go` multiplies cache-write tokens by the model row's cache-write price whatever the TTL. The forecast prices 1-hour writes at 2x input, so on those conversations it reads higher than the cost chip afterwards. The forecast is the one that matches the bill.
- **Anthropic's minimum cacheable prompt is ignored.** Under the minimum (512 to 4,096 tokens by model) nothing is cached. The forecast still prices a warm read. The amounts involved are under a cent.
- **OpenAI retention is assumed in-memory.** If the driver grows a `prompt_cache_retention` setting, `server/costforecast/lifetimes.go` should read it. GPT-5.6 and later also bill writes at 1.25x; that prices correctly only when the model row has a cache-write price.
- **Disabling and re-enabling a catalog model drops its override.** The row is deleted on disable, and `user_models.cost_warning_usd` goes with it. Hand-added rows keep it.
- **No account event on a threshold change.** Another device's open conversation keeps its forecast until its next fetch. Same as the context warning level.
- **Web surface.** In (see "Web redesign"). The web layer calls `conversations.Service.ForecastCost` in process and words the label and its tooltip with `server/costforecast/warning.go` and `arithmetic.go`, ports of PsmithKit's `CostWarning` and `CostForecast.arithmetic(at:)` whose tests assert the same strings. iOS is in (see "iOS redesign"), and Mac (see "Mac").

## How to use this doc

When you defer something, add a one-bullet entry here with: package/file, what was skipped, why, and (if known) when to revisit. When you complete an item, delete it.

Companion to the [design docs](README.md#design): strategic threads are discussed in the relevant subsystem doc; tactical implementation TODOs live here.

## Mac parity with iOS (25 Nov)

- **Deleting stored embeddings has no end-to-end test** (`clients/psmithd-mac/PsmithMac/Settings/IntegrationsPane.swift`, `EmbedderDetail`). The Mac E2E server's fake model has no embeddings endpoint, so nothing is ever stored and the row stays off there. `ParityTests` drive the ask, the cancel and both what-next answers against a seeded view model; the step from a successful delete to the what-next strip is covered only by reading. Revisit when `cmd/demo-seed` serves `/v1/embeddings`.
- **The header model menu is tested through `NSHostingMenu`, not the open menu.** Menu tracking needs the real screen. The items' marks, check and disabled Current item are read from the NSMenu SwiftUI builds for `ModelMenuItems`; how AppKit tints the template marks in a highlighted row is not looked at. The Compress card's model menu builds its items inline and has no such test.
- **Light mode for the new boards.** The canvas says light mode isn't designed for the Mac windows; the parity boards follow that and are dark only.

## Test flakes

- **`server/stream` times out intermittently under package-level parallelism.** `TestStart_PersistsAcrossFlushBoundaries` and `TestIdleTimeout_FinalizesAsErrored` each fail roughly one run in four with `waitFor timeout`, and only when the whole package runs together. Confirmed pre-existing against a clean tree (2026-08-20), so it is fixture contention rather than a bug in what they cover. Both use a 5s `waitFor` against a pgtestdb instance shared with every other parallel test in the package.
- **The idle-timeout tests no longer race.** `TestIdleTimeout_FinalizesAsErrored` and `TestIdleTimeout_ResetsOnEachChunk` used to set the package global `IdleTimeout` to 100ms while running in parallel. The supervisor's idle timer is now injectable and both tests fire it by hand (2026-12-09). `TestStart_PersistsAcrossFlushBoundaries` was not touched.
- **`TestMultiTurn_ConcurrentSendsSerialize` (`server/conversations`) fails about one run in fifteen on its own.** It fires concurrent sends and expects all of them to succeed. `requireNoActiveStream` refuses any send that arrives after another's run has started. Either the test is wrong or the contract is. Decide which.
- **`TestService_SetDefaultProfile_Concurrent` deadlocked about one run in fifteen.** `LockProfilesForDefault` took its row locks in no fixed order. It now has `ORDER BY id` and passed 60 runs in a row (2026-12-09).
- **Two browser tests raced the page load.** `TestBrowser_JMovesToTheNextConversation` and `TestBrowser_SetbPluginReorderByKeyboard` now wait for the page they act on. The remaining `TestBrowser*` tests are still sensitive to load. Run `server/web` alone when it matters.

## Found by the coverage pass (2026-12-09)

Bugs the tests turned up and we did not fix, because each needs a decision or changes a contract. The ones we did fix are in the git history.

Secrets and safety:

- `get_user_plugin_settings` in `server/mcpserver` returns the stored config to the model, `api_key` included. `upsert_user_plugin_settings` promises the model never sees secret values. Decide which fields to redact (the `Global` ones, the `Secret` ones, or both).
- `server/modelproviders/signin.go`: when sign-in succeeds upstream and encrypting the config then fails, the new refresh token is not revoked.
- `server/auth`: `AdminResetPassword` reports success for a user id that does not exist. The UPDATE matches no rows and nothing checks. The web page then redirects as if the password was set.
- `server/profiles/sharing_export.go`: the flattened export walks the parent chain without the ownership check. Not reachable today, because create, update and import all enforce parent ownership.

Wrong error codes. Each returns `Internal` where the caller made the mistake:

- `server/auth`: a duplicate username (should be `AlreadyExists`), a password over 72 bytes (`InvalidArgument`), `UpdateUser` on a missing id (`NotFound`).
- `server/modelproviders`: a duplicate (user, type, label) (`AlreadyExists`), a config patch that is JSON but not an object (`InvalidArgument`). `probe.go` reports any `GetUserModel` error as `NotFound`.
- `server/profiles/sharing_import.go`: two plugins on one ordinal (`InvalidArgument`).
- `server/conversations/device_tools_service.go`: `ListDeviceToolCalls` with an unknown conversation (`NotFound`).

Writes that are not atomic:

- `profiles.Service.UpdateProfile` writes field by field and validates the parent last. A save with a bad parent returns an error after the rename is stored. The web page then says "refused" with the save bar still up.
- `modelproviders.UpdateUserModel` does its upsert and its cost-warning write without a transaction.

Streaming and providers:

- `server/providers/openai`: `pumpChatStream` and `pumpAttempt` send on the output channel without selecting on `ctx.Done()`. A consumer that stops reading leaks the goroutine once the 16-slot buffer fills. The Anthropic, Codex and Claude Code drivers select.
- `server/providers/openai`: the Responses path emits `ChunkDone` after `ChunkError`.
- `server/providers/anthropic`: a tool with an empty `InputSchema` is sent with no `input_schema` key. The API requires one. The OpenAI Responses path defaults to an empty object schema.
- `server/stream/tool_calls.go`: tool arguments that are not valid JSON make `serialise()` fail, and the message loses its whole `tool_calls` record, the valid calls too.
- A failed tool call is stored with `"output": null` next to `error`. The proto says exactly one is set.
- `server/events`: `SubscribeAccountEvents` sends its headers with the first frame. On a quiet account the client's call takes up to 20 seconds to open. One heartbeat on subscribe would fix it.
- `server/langfuse`: `FlushBatchSize` is stored and never read. Flushes happen on the ticker and on `Stop` only.
- `server/speech/openaicompat` passes speed through unclamped. Only reachable by calling the driver directly.

`claudesdk` and `codexsdk`:

- A failed control-protocol handshake leaks the child process until the caller's context ends.
- `Close` cancels the context before it terminates the process, so SIGKILL follows SIGTERM at once and the grace period never applies. `Close`'s return value for a child that exited non-zero is not deterministic.
- One stray non-JSON line on stdout stays in the parser's buffer and poisons every later message until the 1 MiB overflow resets it.
- A `Settings` file path is dropped when `Sandbox` is also set. Only inline JSON is merged. `TestBuildCommand_Sandbox` pins this and has to change with the fix.
- Content blocks marshal with `"type":""`, and `ToolUseBlock` writes `tool_use_id` where the API wants `id`. Nothing marshals blocks today.
- An unknown incoming control-request subtype gets no reply, and a permission callback that returns `(nil, nil)` sends nothing. In both cases the CLI waits forever.
- `SendControlRequest` on a closed protocol still writes and waits out the full timeout.
- `codexsdk`: a slow consumer can lose the terminal Done and usage event, not only deltas. The non-blocking send drops whatever does not fit in the 64-slot buffer.
- `--max-budget-usd` is formatted `%.2f`, so a sub-cent budget rounds to 0.00.

Swift clients:

- On-device titling never fires for a normally created conversation. `ConversationViewModel.maybeGenerateLocalTitle` returns when the conversation has any title. The server seeds every new one with "Profile (YYYY-MM-DD)" and skips its own titling for `apple_foundation` profiles, so those conversations keep the fallback forever. The server treats that fallback as untitled (`titleIsDerivedFallback`). The client has no such check. Fixing it turns a dormant feature on, so it waits for a decision.
- `StreamHub.applyChunk` attaches a live tool result to the last call without one and ignores `tool_use_id`. Two parallel calls show each other's results in the streaming row. The settled message is right. The correct rule depends on the Gemini id-collision case.
- Tests that build an `AppModel` with an account id leave a cache folder under `~/Library/Application Support/Psmith/Accounts/`. About 1,500 have piled up. `AccountManagerTests` is one source. Point those tests at a temp directory and clear the pile.

Dead code, safe to delete: `mergeConversationOverrides` and `deviceFactKeyFromString` in `server/conversations`, `discussion.lastMember` in `plugins/council`, `ptrBool` in `cmd/discover-constraints`, and the `activeRunID` comparison at `server/web/compact.go:74` (it never returns a compression run).

Naming: `server/auth/interceptor.go` uses the identifier `allowlist`. Our word is whitelist.

## Docs stale against the code (found 2026-12-09)

Found while reconstructing the decision records. None is fixed. Each is a doc that says something the code no longer does, unless marked as a code comment. [Decision 34](plan/open-decisions.md) is whether to fix them in one pass.

`design/overview.md`:

- Lines 83 to 86 list the stateful providers and a web client as not yet built, and say `harness_sessions` exists. Both ship. The table was dropped in migration 00052.
- The topology diagram shows only the iOS and Mac clients and four stateless upstreams.
- Line 51 says the Google driver uses `go-genai`. It has used plain HTTP since 2026-04-30.

`design/providers.md`, `streaming.md`, `data-model.md`, `history-builder.md`:

- `providers.md:43` says all three shipped drivers are stateless. Five ship and two are stateful.
- `streaming.md:18`, `:44` and `:66` describe a write per chunk. The code batches (50ms or 16 chunks).
- `streaming.md:56` says a retry continues without restarting the visible stream. Retry ends at the first chunk.
- `data-model.md:27` and `:29` say history is append-only and editing creates a new message. `EditMessage` rewrites in place.
- `data-model.md:39` says any unset field resolves from the parent. `welcome_message` does not ([decision 29](plan/open-decisions.md)).
- `history-builder.md:29` says `compression_summary` is handled as context seeding. The builder skips those rows.

`design/plugins.md`, `compression.md`, `encryption.md`, `tools.md`, `auth-and-users.md`:

- `plugins.md:15` says eleven plugins are linked. Fourteen are. The shipped catalog omits `context_packs` and `council`.
- `plugins.md:28` and `:64` describe `ChunkTransformer` as running in the supervisor. It has no call site.
- `compression.md:37` says promote is deliberately not idempotent. A second promote is refused, and line 24 of the same doc says so.
- `encryption.md` omits three encrypted columns (`user_tts_config.api_key_encrypted`, `user_mcp_servers.config_encrypted`, `conversation_plugins.config_encrypted`) and `PSMITH_DEV_AUTOKEY`.
- `tools.md:60` says adding a device tool is a server release only. The client needs a handler too.
- `auth-and-users.md:27` says `psmith useradd` calls `AuthService.CreateUser`. It inserts the row directly.
- `auth-and-users.md:23` omits that the server starts with a warning when there are no users and no bootstrap credentials.
- `auth-and-users.md:17` says "allowlist".

`schema/`, `api/`, `operations/`, `clients/`, `testing-plan.md`:

- `schema/database.md:3` says migrations run to 00047. There are 60. `:114` says `stream_chunks.payload` is JSONB; migration 00050 made it JSON.
- `api/overview.md:65` says eleven proto files and ten services. There are 13 and 12. `:46` says account events are profile mutations only.
- `operations/building-and-codegen.md:81` describes Layer 2 as Mac only. iOS has 38 test files.
- `clients/ios-reference.md:13` calls PsmithUI "shared SwiftUI atoms"; it holds 32 composite views. `:3` says the Mac is knowingly behind on parity.
- `testing-plan.md:7` to `:9` say the Swift side has no automated coverage, and `:28` that no iOS app exists.
- `plugins/lettered_choices/README.md:59` says the `HistoryTransformer` prunes stale menus. It only adds the reminder now.

Code comments:

- `server/conversations/stateful.go:24` says `history.Build` is not called. It is called with `LatestOnly`.
- `server/profiles/system_profiles.go:43` says a deleted system profile is never resurrected. The code reseeds it ([decision 30](plan/open-decisions.md)).
- `server/stream/stream.go:134` and `:139` say the per-attempt timeout is 60 seconds. It is five minutes.
- `server/streamsvc/service.go:2` and `cmd/psmithd/main.go:128` still say `internal/stream`.
- `pluginapi/prompt.go:102` to `:111` present `FromHeadSameRole` and `DestProviderType` as the way to strip by position and skip Anthropic. Both describe the retired pattern.

Other findings from the same pass:

- A second `psmithd` on the same database would mark the first one's live runs `interrupted` at boot. `MarkRunningAsInterrupted` has no owner scope.
- `sqlc`, `goose` and `buf` come from `PATH` with a version floor and no pin.
- Nothing tests the frozen system prompt on a harness conversation, or what happens when every message carrying a harness handle is deleted.

## Test runs wrote into the real app folder (found 2026-12-10)

Fixed going forward: a test process now keeps its caches and token files in a temporary directory ([planner decisions, row 10](plan/planner-decisions.md)). What is left is on the owner's disk, and we did not touch it:

- `~/Library/Application Support/Psmith/Accounts/` holds about 1,580 folders. All but the real accounts' are left over from test runs since November. The real ones are the ids with a matching `session-<id>.token` in `~/Library/Application Support/PsmithAccounts/`.
- `~/Library/Application Support/Psmith/cache.sqlite` (the cache used when no account is signed in) holds test fixtures. The running app uses the per-account caches, so it likely never read them.
- Cleaning both up is the owner's call. Quit the app first.
- The iOS simulator has its own container and was not affected the same way, but the same seam now applies there.

## Found by the iOS coverage work (2026-12-10)

- A failed tool-input answer shows "The operation couldn't be completed. (PsmithKit.PsmithElicitationError error 1.)". `PsmithError.display` does not describe `PsmithElicitationError`, so the server's message is lost. The fix is a `LocalizedError` conformance in PsmithKit.
- `AddPluginSheet` in the iOS app has no callers. It is tested now and could be deleted.
- Not reachable headless on iOS, so not covered: the system pickers (photos, files, camera), `ASWebAuthenticationSession`, the real HealthKit store, controls inside a SwiftUI `Menu`, tap-gesture toggles in message rows, Read aloud, and notification delegate callbacks. The end-to-end tests reach some of these, and they do not count toward the coverage figure.

## Found by the Mac coverage work (2026-12-10)

Fixed in the same pass, each with a test: "Refresh from catalog" on a model's page kept the old numbers in the form, the optional stepper's arrows only took clicks on the chevron stroke, and deleting a server left the detail on "No servers yet" with servers still listed.

Not fixed:

- Probing a model's capabilities closes its page when it finds something. `ProvidersViewModel.probeModelCapabilities(apply: true)` calls `selectProvider`, which resets `detailMode`, so the "Turned on vision…" line is never seen. The fix is in PsmithKit.
- Removing the selected account leaves the Accounts detail pane blank until a row is clicked.
- `SKGroup`'s border overlay takes clicks on its horizontal midline (no `.allowsHitTesting(false)`). In a one-row group that is the centre of the row's button; it reproduces on onboarding's "Try Again". `MKSlotCard`, `MKCapsule`, `MKInlineBanner`, `MKConfirmCard` and `MKStrip` use the same overlay.
- The profile editor never shows `model.error`. A refused delete or a failed Favorite or Default switch shows nothing, and a failed export after an earlier success still says "Exported". Found by reading, not driven.
- When a plugin's saved settings fail to load, the Plugins pane still says "Needs an api key…" from empty values, over an empty error banner.
- `ElicitCard` and `ElicitSheet` print `String(describing: error)` on a failed answer, so a network failure shows a raw `NSError`.
- The Integrations list puts a "Cloud" chip on Speech when the server's speech config has an empty `kind`.
- Smaller copy: field names lowercased in "Needs an api key", a refused server delete titled "Couldn't save", and "No models on" shown when listing failed.
- Test rig: once any test has shown a conversation-list rename field in one offscreen window, Escape no longer cancels a rename field in a later window in the same process. Three rename tests were left out of `ConversationListTests` for it. We don't know whether a real second window does the same.
- Test order: `MainWindowTests.theHideButtonHidesTheListAndTheHeadersShowButtonBringsItBack` fails when `MainWindowTests` runs alone (`--filter MainWindowTests`) and passes in every full run. Not checked against the tree before this work.
- The command menus and the account menu moved into their own views (`NewItemCommands`, `ViewMenuCommands`, `AccountMenuItems`) so tests can host them. Nobody has looked at the real menu bar since: check that "Hide Conversation List" still flips its title.
- The Mac suite takes 19 minutes, up from 4. It wants splitting before it gates a merge.

## Found by the stream and scale work (2026-12-10)

Fixed in the same pass, each with a test: the streamed reply held its tail back until the stream ended, the parked reply's first line sat under the navigation bar, the tail flashed at stream end, and at 400 messages every chunk re-ran every row. [chat-scroll.md](clients/chat-scroll.md) has the design and the numbers.

Not fixed:

- Opening a 400-message conversation takes about 4.7 seconds in the simulator's debug build. It is the eager stack measuring every row's text. The way out is to mount the newest rows at entry and the rest as the user scrolls back (appended at the content's far end, which can't move an inverted viewport), with an idle backfill so the whole stack is laid out soon after. Not built because it reopens the scroll architecture: `TranscriptSizeAnchor` would have to tell far-end growth from the reply's, and the title's jump to the oldest message would have to mount everything first. Measure on a device with a release build before deciding.
- With VoiceOver or any accessibility client reading the transcript, a 400-message conversation takes about 3 seconds per update (11 for the first read). SwiftUI keeps an accessibility node per row. Found through the test harness, not on a device.
- The Mac transcript still clips a streaming reply at one viewport and shows the rest at the terminal, the design iOS just left. It is not inverted, so the fix is smaller there: stop following when the reply fills the pane and let it grow.
- The Mac reads coarse stream state through the same `StreamHub.statuses` now, but its conversation screen hasn't been measured at 400 messages.
- After a stream ends on iOS nothing holds the reply's top through a keyboard-driven viewport change (the old held position did). Opening the keyboard on a parked reply moves its top under the bar.
- `TouchSynth` drags but can't tap a SwiftUI button. Tests that need a button press under a finger still go through accessibility.

## Found by the self-management tool work (2026-12-10)

- `set_conversation_plugins` still replaces a conversation's whole pipeline. It wants the same one-value tool `set_profile_plugin_config_value` gives profiles.
- A reply that stops at the output limit in plain text (no tool call) still ends without a word about why. The finish reason is on the message; no client shows it.
- An Anthropic conversation with no Max output tokens set now asks for the model's full ceiling. A runaway reply can cost up to that many output tokens where it used to stop at 4,096. The cost forecast doesn't know about the change.
- The cut-off message names the limit only when a setting carries one. When the driver fell back to the model's ceiling the number isn't in the message.

## Found by the markdown layout fixes (2026-12-10)

Fixed, each with a test in `MarkdownLayoutTests` (iOS): a wrapped bullet's lines sat further apart than separate bullets, and a table column holding a sentence was one endless line. Both are in the shared theme (`MarkdownText.swift`): a quarter-em margin between list items, and table cells capped at 260pt with padding, a border and a semibold header row.

- iOS `ProseText` (the fast path for plain prose and flat lists) has its own list spacing, 8pt between items on 23pt lines. It wasn't reported and wasn't changed.
- The Mac draws messages with `SelectableMessageText`, which lays tables out itself. It hasn't been checked against a wide table.
- The web client's table styling wasn't looked at.

## Before telling anyone the repository exists (2026-12-10)

The license is FSL from 2026-12-10 ([ADR-0024](architecture/decisions/ADR-0024-the-project-is-source-available-under-the-functional-source-license.md)) and third-party notices are in place. Still open from the pre-publication pass:

- Two Mac inventory docs carry `/Users/jdp/...` paths.
- The README has no section on building the apps yourself: changing the `dev.jdpedrie` bundle prefix, signing with your own team, and the HealthKit entitlement a free Apple account may not provision.
- `origin` points at the repository's old name and pushes only succeed on a retry.
- No contribution terms. Until there are, pull requests aren't accepted; the README should say so.
- The 91 modules in the wider Go module graph that the server doesn't link weren't checked for license.
- Whether `psmith.home`, `nas.local` and `kokoro.lan` in tests and fixtures are real machine names.


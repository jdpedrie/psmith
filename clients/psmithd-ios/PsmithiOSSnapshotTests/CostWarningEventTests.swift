import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
import PsmithKit
import PsmithUI

/// A clock a test moves by hand.
final class FakeClock: @unchecked Sendable {
    private let lock = NSLock()
    private var time: Date
    init(_ time: Date = Date()) { self.time = time }
    var now: Date {
        lock.lock(); defer { lock.unlock() }
        return time
    }
    func advance(_ seconds: TimeInterval) {
        lock.lock(); defer { lock.unlock() }
        time = time.addingTimeInterval(seconds)
    }
}

/// The context meter, the composer's cost label and the cost warning
/// settings, mounted in a real window and read or driven through the
/// accessibility tree.
@MainActor
final class CostWarningEventTests: XCTestCase {
    private static let expiredLabel = "Cache expired, about $0.94 to send"

    // MARK: Context meter

    func testMeterToneAndLabelFollowTheWarningLevel() {
        func read(_ tokens: Int32?, _ level: Int32) -> (ContextMeterRing.Tone, Double, String) {
            let m = ContextMeter.evaluate(tokens: tokens, warningLevel: level)
            return (ContextMeterRing.tone(m.state), m.fraction, ContextMeterRing.accessibilityLabel(m, warningLevel: level))
        }
        var r = read(40_000, 100_000)
        XCTAssertEqual(r.0, .quiet)
        XCTAssertEqual(r.1, 0.4, accuracy: 0.0001)
        XCTAssertEqual(r.2, "Conversation info. Context is at 40% of your warning level")

        r = read(89_999, 100_000)
        XCTAssertEqual(r.0, .quiet, "yellow starts at 90%, not before")
        r = read(90_000, 100_000)
        XCTAssertEqual(r.0, .near)
        XCTAssertEqual(r.2, "Conversation info. Context is at 90% of your warning level")
        r = read(99_900, 100_000)
        XCTAssertEqual(r.0, .near)
        XCTAssertEqual(r.2, "Conversation info. Context is at 99% of your warning level", "100% is said only once it is red")

        r = read(100_000, 100_000)
        XCTAssertEqual(r.0, .over)
        XCTAssertEqual(r.1, 1)
        r = read(340_000, 100_000)
        XCTAssertEqual(r.0, .over)
        XCTAssertEqual(r.1, 1, "past the level the ring stays full")
        XCTAssertEqual(r.2, "Conversation info. Context is past your warning level")

        r = read(340_000, 0)
        XCTAssertEqual(r.0, .quiet)
        XCTAssertEqual(r.1, 0, "no level set draws an empty track")
        XCTAssertEqual(r.2, "Conversation info")
    }

    /// The Info button reads the meter, and the chat says nothing about
    /// context size, even past the level and near the model's window.
    func testInfoButtonCarriesTheMeterAndTheChatCarriesNoContextText() {
        var vm: ConversationViewModel?
        let host = IKEventHost(ConversationProbeTests.screen(
            .init(tokenCount: 93_000, warningLevel: 100_000, configure: { m, _ in vm = m })))
        XCTAssertTrue(host.has("Conversation info. Context is at 93% of your warning level"), "Have: \(host.labels())")

        // 95% of the 200k window and well past the level: the state that
        // used to put a banner over the composer.
        vm?.tokenCount = 190_000
        host.settle()
        XCTAssertTrue(host.has("Conversation info. Context is past your warning level"), "Have: \(host.labels())")
        let chatter = host.labels().filter {
            let l = $0.lowercased()
            return l.contains("% full") || l.contains("slower and dearer") || l.contains("this context is")
        }
        XCTAssertEqual(chatter, [], "the chat still carries a context-size message")
    }

    func testInfoButtonIsPlainWithNoWarningLevel() {
        let host = IKEventHost(ConversationProbeTests.screen(.init(tokenCount: 190_000, warningLevel: 0)))
        XCTAssertTrue(host.has("Conversation info"), "Have: \(host.labels())")
    }

    // MARK: Cost label

    private func composerHost(_ hooks: CostLabelHooks, pane: CGFloat = 390, stream: StreamHub.ActiveStream? = nil,
                              draft: String = "And on older phones?") -> IKEventHost {
        let app = SnapshotStubs.makeAppModel(models: [Convo.opus, Convo.haiku], profiles: Board.profiles)
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: Board.mainList,
                                                         profiles: Board.profiles)
        let vm = Convo.model(Convo.conversation, client: app.client, stream: stream, draft: draft)
        return IKEventHost(
            Composer(model: vm, ui: ConversationUIState())
                .frame(width: min(pane, 390) - 24)
                .environment(app)
                .environment(convos)
                .environment(\.chatPaneWidth, pane)
                .environment(\.costLabelHooks, hooks))
    }

    /// The cache runs out while the composer sits idle: nothing is
    /// touched, and the label is there after the expiry.
    func testLabelShowsByItselfWhenTheCacheExpires() {
        let expiry = Date().addingTimeInterval(1.2)
        let host = composerHost(CostLabelHooks(forecast: CostBoard.expiring(at: expiry)))
        XCTAssertLessThan(Date(), expiry, "the mount outlasted the forecast's cache")
        XCTAssertFalse(host.has(Self.expiredLabel), "the label showed while the cache was warm")

        let deadline = expiry.addingTimeInterval(3)
        while !host.has(Self.expiredLabel) && Date() < deadline { RunLoop.main.run(until: Date().addingTimeInterval(0.05)) }
        XCTAssertTrue(host.has(Self.expiredLabel), "the label never showed after the cache expired. Have: \(host.labels())")
        XCTAssertGreaterThanOrEqual(Date(), expiry)
    }

    /// The wait is armed for the expiry and for nothing after it.
    func testTheWaitIsArmedOnceForTheExpiry() {
        let now = Date()
        let forecast = CostBoard.expiring(at: now.addingTimeInterval(240))
        XCTAssertEqual(ComposerCostLabel.delay(forecast, now: now) ?? -1, 240, accuracy: 0.001)
        XCTAssertNil(ComposerCostLabel.delay(forecast, now: now.addingTimeInterval(240)), "nothing is scheduled once it expired")
        XCTAssertNil(ComposerCostLabel.delay(forecast, now: now.addingTimeInterval(900)))
        XCTAssertNil(ComposerCostLabel.delay(CostBoard.expired(), now: now), "a cold forecast has nothing to wait for")
        XCTAssertNil(ComposerCostLabel.delay(nil, now: now))
    }

    /// A suspended app's wait doesn't run; coming back reads the clock.
    func testLabelReadsTheClockAgainOnReturnToTheForeground() {
        let clock = FakeClock()
        let hooks = CostLabelHooks(forecast: CostBoard.expiring(at: clock.now.addingTimeInterval(3_600)),
                                   now: { clock.now })
        let host = composerHost(hooks)
        XCTAssertFalse(host.has(Self.expiredLabel))
        clock.advance(7_200)
        host.settle()
        XCTAssertFalse(host.has(Self.expiredLabel), "nothing told the label to look again yet")
        NotificationCenter.default.post(name: UIApplication.didBecomeActiveNotification, object: nil)
        host.settle()
        XCTAssertTrue(host.has(Self.expiredLabel), "Have: \(host.labels())")
    }

    func testNoLabelWhileAReplyStreams() {
        let host = composerHost(CostLabelHooks(forecast: CostBoard.expired()),
                                stream: Convo.stream(text: "Past a few hundred rows"))
        XCTAssertTrue(host.has("Stop the reply"), "Have: \(host.labels())")
        XCTAssertFalse(host.has(Self.expiredLabel))
    }

    func testNoLabelAtTheThresholdOrWithNoForecast() {
        let atThreshold = CostForecast(thresholdUSD: 0.94, thresholdSource: .globalFixed, warmCostUSD: 0.94,
                                       coldCostUSD: 0.94, coldReason: .expired)
        var host = composerHost(CostLabelHooks(forecast: atThreshold))
        XCTAssertFalse(host.labels().contains { $0.contains("to send") }, "equal to the threshold is not above it")
        host = composerHost(CostLabelHooks(forecast: nil))
        XCTAssertFalse(host.labels().contains { $0.contains("to send") })
    }

    func testEachWordingIsSpokenInFull() {
        var host = composerHost(CostLabelHooks(forecast: CostBoard.modelChanged))
        XCTAssertTrue(host.has("Model changed, about $0.94 to send"), "Have: \(host.labels())")
        host = composerHost(CostLabelHooks(forecast: CostBoard.large))
        XCTAssertTrue(host.has("About $0.52 to send"), "Have: \(host.labels())")
    }

    /// The reason is shown whole or not at all, and the amount goes last.
    func testWordingsStepDownWhole() {
        let expired = CostWarning(amountUSD: 0.94, reason: .cacheExpired)
        XCTAssertEqual(ComposerCostLabel.wordings(expired, roomy: true),
                       ["Cache expired · about $0.94", "about $0.94", "$0.94"])
        XCTAssertEqual(ComposerCostLabel.wordings(expired, roomy: false), ["about $0.94", "$0.94"])
        let large = CostWarning(amountUSD: 0.52, reason: .none)
        XCTAssertEqual(ComposerCostLabel.wordings(large, roomy: true), ["About $0.52 to send", "about $0.52", "$0.52"])
        let tiny = CostWarning(amountUSD: 0.004, reason: .modelChanged)
        XCTAssertEqual(ComposerCostLabel.wordings(tiny, roomy: false), ["under $0.01"])
    }

    /// What is drawn: the amount alone on a phone, the reason with it
    /// where the pane is wide, never a cut-off reason.
    func testPhoneDrawsTheAmountAndAWidePaneDrawsTheReason() {
        func drawn(pane: CGFloat) -> String {
            let host = composerHost(CostLabelHooks(forecast: CostBoard.expired()), pane: pane, draft: "")
            let w = host.window
            let image = UIGraphicsImageRenderer(bounds: w.bounds).image { _ in
                w.drawHierarchy(in: w.bounds, afterScreenUpdates: true)
            }
            return E2ETimeline.recognize(image).lowercased()
        }
        let phone = drawn(pane: 390)
        XCTAssertTrue(phone.contains("about $0.94"), "the phone lost the amount: \(phone)")
        XCTAssertTrue(phone.contains("claude opus 4.7"), "the label took the model's name: \(phone)")
        XCTAssertFalse(phone.contains("cache") || phone.contains("expired") || phone.contains("…"),
                       "the phone drew part of the reason: \(phone)")
    }

    func testAWidePaneDrawsTheReason() {
        let app = SnapshotStubs.makeAppModel(models: [Convo.opus, Convo.haiku], profiles: Board.profiles)
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: Board.mainList,
                                                         profiles: Board.profiles)
        let vm = Convo.model(Convo.conversation, client: app.client)
        let image = IKRender.image(
            Composer(model: vm, ui: ConversationUIState()).frame(width: 568)
                .environment(app).environment(convos)
                .environment(\.chatPaneWidth, 600)
                .environment(\.costLabelHooks, CostLabelHooks(forecast: CostBoard.expired())),
            size: IKRender.Size(label: "600", width: 600, height: 300), dark: true)
        let text = E2ETimeline.recognize(image).lowercased()
        XCTAssertTrue(text.contains("cache expired"), "the wide pane lost the reason: \(text)")
        XCTAssertTrue(text.contains("about $0.94"), "the wide pane lost the amount: \(text)")
    }

    /// The label takes spare width in the row and no height: Send, the
    /// model and the field are where they were without it.
    func testComposerKeepsItsSizeAndNothingMoves() {
        func frames(_ forecast: CostForecast?) -> [String: CGRect] {
            let host = composerHost(CostLabelHooks(forecast: forecast))
            var out: [String: CGRect] = [:]
            for label in ["Send", "Model", "Call settings", "Add photos, files and actions"] {
                out[label] = host.frame(label)
            }
            return out
        }
        let without = frames(nil)
        let with = frames(CostBoard.expired())
        XCTAssertEqual(without.count, 4)
        XCTAssertFalse(without.values.contains(.zero), "a control wasn't found: \(without)")
        XCTAssertEqual(with, without, "the label moved or resized the composer's controls")
        // The model's name keeps its full width beside the label: icon,
        // gap, "Claude Opus 4.7" at 14 points and the chip's padding.
        XCTAssertGreaterThan(with["Model"]?.width ?? 0, 135, "the label squeezed the model's name")
        XCTAssertEqual(with["Send"]?.height, 36)
    }

    // MARK: General settings

    @MainActor
    private final class GeneralRig {
        var mode: PsmithCostWarningMode
        var modes: [PsmithCostWarningMode] = []
        var shares: [Double] = []
        var fixeds: [Double] = []
        /// Every write in order, to see a pending value land before a switch.
        var log: [String] = []
        let delay: Duration
        init(mode: PsmithCostWarningMode = .share, delay: Duration = .milliseconds(60)) {
            self.mode = mode
            self.delay = delay
        }
        lazy var host = IKEventHost(SettingsPushed { GeneralRigView(rig: self, mode: mode) }
            .settingsEnvironment(SettingsBoard.app()))
    }

    private struct GeneralRigView: View {
        let rig: GeneralRig
        @State var mode: PsmithCostWarningMode
        @State private var share = 10.0
        @State private var fixed = 0.5
        var body: some View {
            SettingsGeneralScreen(
                warnTokens: 100_000, warnError: nil, onSetWarn: { _ in }, usedBytes: 0, capMB: .constant(100),
                clearing: false, confirmingClear: .constant(false), onClear: {},
                costMode: mode, costSharePercent: share, costFixedUSD: fixed,
                onSetCostMode: { mode = $0; rig.mode = $0; rig.modes.append($0); rig.log.append("mode") },
                onSetCostShare: { share = $0; rig.shares.append($0); rig.log.append("share \($0)") },
                onSetCostFixed: { fixed = $0; rig.fixeds.append($0); rig.log.append("fixed \($0)") },
                costCommitDelay: rig.delay)
        }
    }

    private func field(_ label: String, placeholder: String, in host: IKEventHost) -> UITextField? {
        func find(_ view: UIView) -> UITextField? {
            if let f = view as? UITextField, f.accessibilityLabel == label || f.placeholder == placeholder { return f }
            for sub in view.subviews { if let f = find(sub) { return f } }
            return nil
        }
        return find(host.window)
    }

    private func type(_ text: String, into field: UITextField) {
        field.becomeFirstResponder()
        field.text = ""
        field.insertText(text)
    }

    func testShareSavesAValueInRangeAndTheFooterFollows() throws {
        let rig = GeneralRig()
        XCTAssertTrue(rig.host.has("Share of input price"))
        XCTAssertTrue(rig.host.labels().contains { $0.contains("The ring on a conversation’s Info button") },
                      "the context warning footer still describes the old chip")
        let f = try XCTUnwrap(field("Share of the model’s input price", placeholder: "10", in: rig.host), "no share field")
        XCTAssertEqual(f.text, "10")
        XCTAssertEqual(f.keyboardType, .decimalPad)
        XCTAssertTrue(rig.host.labels().contains { $0.contains("more than 10% of the model’s price") && $0.contains("$0.50 on a $5 model") })

        type("25", into: f)
        rig.host.settle()
        XCTAssertEqual(rig.shares, [25])
        XCTAssertTrue(rig.host.labels().contains { $0.contains("more than 25% of the model’s price") && $0.contains("$1.25 on a $5 model") },
                      "Have: \(rig.host.labels())")
    }

    func testShareOutsideItsRangeIsHeldWithAMessage() throws {
        let rig = GeneralRig()
        let f = try XCTUnwrap(field("Share of the model’s input price", placeholder: "10", in: rig.host))
        for bad in ["1500", "0", "-5", "abc"] {
            type(bad, into: f)
            rig.host.settle()
            XCTAssertEqual(rig.shares, [], "“\(bad)” was saved")
            XCTAssertTrue(rig.host.has("Enter a share above 0%, up to 1,000%."), "no message for “\(bad)”")
        }
        type("1000", into: f)
        rig.host.settle()
        XCTAssertEqual(rig.shares, [1000], "the top of the range is allowed")
        XCTAssertFalse(rig.host.has("Enter a share above 0%, up to 1,000%."))
    }

    func testFixedAmountSwitchesTheFieldToDollars() throws {
        let rig = GeneralRig()
        rig.host.press("Fixed amount")
        XCTAssertEqual(rig.modes, [.fixed])
        let f = try XCTUnwrap(field("Amount in dollars", placeholder: "0.50", in: rig.host), "no amount field")
        XCTAssertEqual(f.text, "0.50")
        XCTAssertTrue(rig.host.labels().contains { $0.contains("more than $0.50, the same amount on every model") })

        type("0", into: f)
        rig.host.settle()
        XCTAssertEqual(rig.fixeds, [], "zero was saved")
        XCTAssertTrue(rig.host.has("Enter an amount above $0."))

        type("0.75", into: f)
        rig.host.settle()
        XCTAssertEqual(rig.fixeds, [0.75])
        XCTAssertFalse(rig.host.has("Enter an amount above $0."))
        XCTAssertTrue(rig.host.labels().contains { $0.contains("more than $0.75, the same amount on every model") })
    }

    /// A value still inside its pause is saved before the mode changes,
    /// not dropped.
    func testATypedValueSavesBeforeTheModeSwitches() throws {
        let rig = GeneralRig(delay: .seconds(30))
        let f = try XCTUnwrap(field("Share of the model’s input price", placeholder: "10", in: rig.host))
        type("40", into: f)
        rig.host.settle()
        XCTAssertEqual(rig.shares, [], "the pause hadn't run out")
        rig.host.press("Fixed amount")
        XCTAssertEqual(rig.log, ["share 40.0", "mode"])
    }

    func testThresholdWording() {
        XCTAssertEqual(CostThresholdText.dollars(0.5), "0.50")
        XCTAssertEqual(CostThresholdText.dollars(2), "2.00")
        XCTAssertEqual(CostThresholdText.dollars(0.005), "0.005")
        XCTAssertEqual(CostThresholdText.dollars(0.125), "0.125")
        XCTAssertEqual(CostThresholdText.share(10), "10")
        XCTAssertEqual(CostThresholdText.share(12.5), "12.5")
        XCTAssertEqual(CostThresholdText.percent(0.25), "0.25%")
        XCTAssertEqual(CostThresholdText.parse(" $0.75 "), 0.75)
        XCTAssertEqual(CostThresholdText.parse("12.5%"), 12.5)
        XCTAssertNil(CostThresholdText.parse(""))
        XCTAssertNil(CostThresholdText.parse("ten"))
        XCTAssertFalse(CostThresholdText.validShare(0))
        XCTAssertTrue(CostThresholdText.validShare(1000))
        XCTAssertFalse(CostThresholdText.validShare(1000.01))
        XCTAssertFalse(CostThresholdText.validAmount(0))
        XCTAssertFalse(CostThresholdText.validAmount(nil))
        XCTAssertTrue(CostThresholdText.validAmount(0.01))
        XCTAssertEqual(CostThresholdText.source(.globalShare, sharePercent: 10), "10% of input price")
        XCTAssertEqual(CostThresholdText.source(.globalFixed, sharePercent: 10), "fixed amount")
        XCTAssertEqual(CostThresholdText.source(.model, sharePercent: nil), "this model")
        let g = CostThresholdText.global(PsmithUserPreferences.defaults, inputPerMillion: 5)
        XCTAssertEqual(g?.amount, "$0.50")
        XCTAssertEqual(g?.source, "10% of input price")
        XCTAssertNil(CostThresholdText.global(PsmithUserPreferences.defaults, inputPerMillion: nil)?.amount)
    }

    // MARK: Model settings

    private func modelHost(_ model: PsmithUserModel) -> IKEventHost {
        IKEventHost(PushedHost { ModelDetailScreen(provider: ModelsBoard.anthropic, mode: .edit(model)) }
            .environment(ModelsBoard.app()))
    }

    func testModelFormCarriesTheOverride() {
        var form = ModelForm(CostBoard.haikuCustom)
        let saved = form
        XCTAssertTrue(form.costCustom)
        XCTAssertEqual(form.costAmount, "0.05")
        XCTAssertEqual(form.costWarningUSD, 0.05)
        XCTAssertEqual(form.changes(from: saved), 0)

        form.costAmount = "0.050"
        XCTAssertEqual(form.changes(from: saved), 0, "the same amount typed another way is no change")
        form.costAmount = "0.08"
        XCTAssertEqual(form.changes(from: saved), 1)
        XCTAssertTrue(form.canSave)

        form.costAmount = "0"
        XCTAssertTrue(form.costInvalid)
        XCTAssertFalse(form.canSave, "a custom amount of zero can be saved")
        XCTAssertNil(form.costWarningUSD)
        form.costAmount = ""
        XCTAssertFalse(form.canSave)

        form.costCustom = false
        XCTAssertNil(form.costWarningUSD, "Use global must clear the override")
        XCTAssertTrue(form.canSave)
        XCTAssertEqual(form.changes(from: saved), 1)

        let global = ModelForm(CostBoard.opus)
        XCTAssertFalse(global.costCustom)
        XCTAssertNil(global.costWarningUSD)
    }

    /// Use global reads out what it comes to; Custom starts from that
    /// amount and stages one change; an amount of zero holds Save.
    func testModelGoesCustomAndBack() throws {
        let host = modelHost(CostBoard.opus)
        XCTAssertTrue(host.has("$0.50 · 10% of input price"), "Have: \(host.labels())")
        XCTAssertFalse(host.has("1 unsaved change"))
        let w = host.window
        let drawn = E2ETimeline.recognize(UIGraphicsImageRenderer(bounds: w.bounds).image { _ in
            w.drawHierarchy(in: w.bounds, afterScreenUpdates: true)
        }).lowercased()
        XCTAssertTrue(drawn.contains("10% of input price"), "the resolved figure is cut off: \(drawn)")

        host.press("Custom")
        let f = try XCTUnwrap(field("Amount in dollars", placeholder: "0.50", in: host), "no amount field")
        XCTAssertEqual(f.text, "0.50", "Custom starts from the global amount")
        XCTAssertTrue(host.has("1 unsaved change"), "Have: \(host.labels())")
        XCTAssertTrue(host.labels().contains { $0.contains("Use global goes back to $0.50, which is 10% of its input price") })

        type("0", into: f)
        host.settle()
        XCTAssertTrue(host.has("Enter an amount above $0."))
        XCTAssertEqual(host.isEnabled("Save"), false, "Save is offered for an amount of zero")

        type("0.20", into: f)
        host.settle()
        XCTAssertFalse(host.has("Enter an amount above $0."))
        XCTAssertEqual(host.isEnabled("Save"), true)

        host.press("Use global")
        XCTAssertFalse(host.has("1 unsaved change"), "back on global there is nothing to save")
        XCTAssertTrue(host.has("$0.50 · 10% of input price"))
    }

    func testClearingAModelsOverrideIsAChangeToSave() throws {
        let host = modelHost(CostBoard.haikuCustom)
        let f = try XCTUnwrap(field("Amount in dollars", placeholder: "0.50", in: host))
        XCTAssertEqual(f.text, "0.05")
        XCTAssertFalse(host.has("1 unsaved change"))
        host.press("Use global")
        XCTAssertTrue(host.has("1 unsaved change"), "Have: \(host.labels())")
        XCTAssertTrue(host.has("$0.10 · 10% of input price"), "Have: \(host.labels())")
        host.press("Revert")
        XCTAssertFalse(host.has("1 unsaved change"))
        XCTAssertNotNil(field("Amount in dollars", placeholder: "0.50", in: host), "Revert didn't bring the override back")
    }

    // MARK: Info

    private func infoHost(_ vm: ConversationViewModel) -> IKEventHost {
        let app = PagesBoard.app()
        let convos = SnapshotStubs.makeConversationsModel(client: app.client, conversations: [PagesBoard.conversation],
                                                         profiles: Board.profiles)
        return IKEventHost(NavigationStack { ConversationInfoScreen(model: vm, tab: .settings, autoload: false) }
            .environment(app).environment(convos).settingsEnvironment(app))
    }

    func testInfoReadsOutTheThresholdAndKeepsEveryRow() {
        let vm = PagesBoard.viewModel()
        vm.availableModels = [CostBoard.opus]
        let host = infoHost(vm)
        let labels = host.labels()
        for row in ["Temperature", "Top P", "Max output", "Top K", "Thinking", "Explicit cache", "Stop sequences"] {
            XCTAssertTrue(labels.contains { $0.contains(row) }, "the \(row) row is gone. Have: \(labels)")
        }
        XCTAssertTrue(labels.contains { $0.contains("$0.50") && $0.contains("10% of input price") },
                      "no resolved cost warning. Have: \(labels)")
        XCTAssertTrue(host.has("Model settings"))
        XCTAssertTrue(host.has("General settings"))
    }

    func testInfoShowsAModelsOwnThreshold() {
        let vm = PagesBoard.viewModel()
        vm.availableModels = [CostBoard.priced("claude-opus-4-7", "Claude Opus 4.7", input: 5, output: 25, cacheRead: 0.5,
                                               cacheWrite: 6.25, costWarningUSD: 2)]
        let labels = infoHost(vm).labels()
        XCTAssertTrue(labels.contains { $0.contains("$2.00") && $0.contains("this model") }, "Have: \(labels)")
    }

    func testInfoGeneralSettingsLinkOpensGeneral() {
        let host = infoHost(PagesBoard.viewModel())
        host.press("General settings")
        host.settle()
        XCTAssertTrue(host.has("Share of input price"), "General never opened. Have: \(host.labels())")
        XCTAssertTrue(host.has("Fixed amount"))
    }
}

extension IKEventHost {
    private func node(_ label: String) -> NSObject? {
        var found: NSObject?
        func walk(_ n: NSObject, _ depth: Int) {
            guard found == nil, depth < 80 else { return }
            if let v = n as? UIView, v.isHidden || v.alpha == 0 { return }
            if n.isAccessibilityElement, n.accessibilityLabel == label { found = n; return }
            if let v = n as? UIView { v.subviews.forEach { walk($0, depth + 1) } }
            if let els = n.accessibilityElements as? [NSObject] {
                els.forEach { walk($0, depth + 1) }
            } else {
                let c = n.accessibilityElementCount()
                if c != NSNotFound, c > 0 {
                    for i in 0..<c { if let e = n.accessibilityElement(at: i) as? NSObject { walk(e, depth + 1) } }
                }
            }
        }
        walk(window, 0)
        return found
    }

    /// The accessibility frame of the element labelled `label`, or zero.
    func frame(_ label: String) -> CGRect { node(label)?.accessibilityFrame ?? .zero }

    /// Whether the control labelled `label` takes a press; nil when absent.
    func isEnabled(_ label: String) -> Bool? {
        node(label).map { !$0.accessibilityTraits.contains(.notEnabled) }
    }
}

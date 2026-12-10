import Testing
import AppKit
import SwiftUI
@testable import PsmithMac
import PsmithKit
import PsmithUI

extension Bench {
    /// Clicks a control three points above its middle. A group's border
    /// (`SKGroup`'s stroked overlay) takes a click that lands exactly on
    /// its own horizontal midline, which in a one-row group is the
    /// middle of the row's button: a click there never reaches it.
    @discardableResult
    func clickAboveMiddle(_ label: String, timeout: TimeInterval = 5,
                          sourceLocation: SourceLocation = #_sourceLocation) async -> Bool {
        let end = Date().addingTimeInterval(timeout)
        while control(label) == nil && Date() < end { await pump(0.1) }
        guard let e = control(label), let f = frame(e), window.contentView!.bounds.contains(CGPoint(x: f.midX, y: f.midY)) else {
            Issue.record("No control “\(label)” inside the window. On screen: \(labels())", sourceLocation: sourceLocation)
            return false
        }
        await click(at: CGPoint(x: f.midX, y: f.midY - 3))
        return true
    }
}

extension BenchWorld {
    /// The stub world around `app`: for a view whose `AppModel` a test
    /// built itself.
    func wrap<V: View>(_ view: V, app: AppModel) -> some View {
        wrap(view.environment(app))
    }
}

extension Bench {
    /// The rendered colour at a point given from the window's top-left.
    func pixel(at p: CGPoint) -> NSColor? {
        let host = window.contentView!
        host.layoutSubtreeIfNeeded()
        guard let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { return nil }
        host.cacheDisplay(in: host.bounds, to: rep)
        let scale = CGFloat(rep.pixelsWide) / host.bounds.width
        return rep.colorAt(x: Int(p.x * scale), y: Int(p.y * scale))?.usingColorSpace(.sRGB)
    }
}

extension View {
    /// Fills the bench window from the top, so a card's stage is one
    /// ground edge to edge.
    func shellStage() -> some View {
        frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
    }
}

/// A fake server holding a set-up account: one provider with an enabled
/// model, one profile, and the conversations a test gives it.
enum ShellServer {
    nonisolated static func conversation(_ id: String, _ title: String, minutesAgo: Double = 5) -> Psmith_V1_Conversation {
        var c = Psmith_V1_Conversation()
        c.id = id
        c.profileID = "profile-default"
        c.title = title
        c.activeContextID = "context-\(id)-1"
        c.ownerUserID = "user-fixed-1"
        let at = Date().addingTimeInterval(-minutesAgo * 60)
        c.createdAt = .init(date: at)
        c.updatedAt = .init(date: at)
        c.lastActivityAt = .init(date: at)
        return c
    }

    static func serveProviders(_ backend: FakeBackend, models: Int = 1) {
        var provider = Psmith_V1_UserModelProvider()
        provider.id = "provider-anthropic"
        provider.type = "anthropic"
        provider.label = "Anthropic"
        var list = Psmith_V1_ListUserModelProvidersResponse()
        list.providers = [provider]
        backend.stub("ModelProvidersService/ListUserModelProviders", list)
        var detail = Psmith_V1_GetUserModelProviderResponse()
        detail.provider = provider
        detail.enabledModels = (0..<models).map { _ in
            var m = Psmith_V1_UserModel()
            m.userModelProviderID = "provider-anthropic"
            m.modelID = "claude-opus-4-7"
            m.displayName = "Claude Opus 4.7"
            return m
        }
        backend.stub("ModelProvidersService/GetUserModelProvider", detail)
    }

    static func serveProfiles(_ backend: FakeBackend, parentOnly: Bool = false) {
        var profile = Psmith_V1_Profile()
        profile.id = "profile-default"
        profile.name = "Default"
        profile.parentOnly = parentOnly
        var list = Psmith_V1_ListProfilesResponse()
        list.profiles = [profile]
        backend.stub("ProfilesService/ListProfiles", list)
    }

    static func serveConversations(_ backend: FakeBackend, _ held: Locked<[Psmith_V1_Conversation]>) {
        backend.on("ConversationsService/ListConversations") { (req: Psmith_V1_ListConversationsRequest) in
            var out = Psmith_V1_ListConversationsResponse()
            if !req.archived { out.conversations = held.value }
            return out
        }
    }
}

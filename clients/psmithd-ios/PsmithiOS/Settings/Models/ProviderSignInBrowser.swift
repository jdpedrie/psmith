import AuthenticationServices
import Observation
import SwiftUI
import UIKit
import PsmithKit

/// Where a provider's sign-in page is shown. It has to keep the app in the
/// foreground: the redirect lands on a listener inside the app
/// (`LoopbackCallbackListener`), and iOS suspends that listener once the
/// app is in the background.
@MainActor
protocol ProviderSignInBrowser: AnyObject, Sendable {
    /// Shows `url`. `onUserClose` runs if the user closes the browser
    /// themselves, never after `close()`. Returns false if nothing could
    /// be shown.
    func open(_ url: URL, onUserClose: @escaping @MainActor () -> Void) -> Bool
    func close()
}

extension EnvironmentValues {
    /// Nil means the system one, `AuthSessionBrowser.shared`.
    @Entry var providerSignInBrowser: (any ProviderSignInBrowser)?
}

/// The system sign-in sheet. It shares Safari's cookies, so someone already
/// signed in to the provider there doesn't type a password again.
@MainActor
final class AuthSessionBrowser: NSObject, ProviderSignInBrowser, ASWebAuthenticationPresentationContextProviding {
    static let shared = AuthSessionBrowser()

    /// The session wants a scheme to watch for. The provider never
    /// redirects to this one: the loopback listener ends the flow and we
    /// close the sheet ourselves.
    static let unusedCallbackScheme = "psmith-provider-sign-in"

    /// A private session skips the system's "wants to use … to sign in"
    /// prompt and Safari's cookies. Tests set it; the app doesn't.
    var ephemeral = false

    private var session: ASWebAuthenticationSession?
    private var current: UUID?

    func open(_ url: URL, onUserClose: @escaping @MainActor () -> Void) -> Bool {
        close()
        let token = UUID()
        let session = ASWebAuthenticationSession(
            url: url, callbackURLScheme: Self.unusedCallbackScheme,
            completionHandler: Self.completion { [weak self] in
                guard let self, self.current == token else { return }
                self.current = nil
                self.session = nil
                onUserClose()
            })
        session.presentationContextProvider = self
        session.prefersEphemeralWebBrowserSession = ephemeral
        current = token
        self.session = session
        guard session.start() else {
            current = nil
            self.session = nil
            return false
        }
        return true
    }

    func close() {
        current = nil
        session?.cancel()
        session = nil
    }

    // The system may call the handler off the main thread, so it can't be
    // a closure formed in main-actor code.
    nonisolated private static func completion(
        _ ended: @escaping @MainActor () -> Void
    ) -> ASWebAuthenticationSession.CompletionHandler {
        { _, _ in Task { @MainActor in ended() } }
    }

    nonisolated func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        MainActor.assumeIsolated {
            let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
            let scene = scenes.first { $0.activationState == .foregroundActive } ?? scenes.first
            if let window = scene?.keyWindow ?? scene?.windows.first { return window }
            return scene.map(UIWindow.init(windowScene:)) ?? ASPresentationAnchor()
        }
    }
}

/// How a sign-in run from a screen ended.
enum ProviderSignInOutcome {
    case signedIn(PsmithUserModelProvider)
    /// Closed by the user, or replaced by a newer sign-in.
    case cancelled
    /// The message is in the coordinator's state.
    case failed
    case couldNotOpen
}

/// What a screen shows for the sign-in it started.
enum ProviderSignInPhase: Equatable {
    case idle
    case working
    case failed(String)

    static let couldNotOpenMessage = "Psmith couldn’t open the sign-in page. Try again."
}

extension ProviderSignInCoordinator {
    /// The coordinator runs one sign-in at a time for the whole app. A
    /// screen only shows progress and failures of the one it would start.
    func phase(kind: PsmithProviderSignInKind, providerID: String?) -> ProviderSignInPhase {
        guard activeKind == kind, activeProviderID == providerID else { return .idle }
        switch state {
        case .idle: return .idle
        case .starting, .waiting, .finishing: return .working
        case .failed(let message): return .failed(message)
        }
    }

    /// Runs a sign-in with `browser` showing the provider's page. The
    /// browser is closed as soon as the redirect has been caught, and the
    /// sign-in is cancelled if the user closes the browser first.
    func run(kind: PsmithProviderSignInKind, providerID: String? = nil,
             in browser: any ProviderSignInBrowser) async -> ProviderSignInOutcome {
        var opened = true
        defer { browser.close() }
        do {
            let provider = try await signIn(kind: kind, providerID: providerID) { [weak self] url in
                opened = browser.open(url) { self?.cancel() }
                if opened {
                    self?.closeAfterWaiting(browser)
                } else {
                    self?.cancel()
                }
            }
            return .signedIn(provider)
        } catch is CancellationError {
            return opened ? .cancelled : .couldNotOpen
        } catch {
            return .failed
        }
    }

    /// Closes `browser` once the state is no longer `.waiting`: the
    /// redirect is in hand, and the server's part needs no page.
    private func closeAfterWaiting(_ browser: any ProviderSignInBrowser) {
        withObservationTracking {
            _ = state
        } onChange: { [weak self] in
            // onChange runs before the new value is set, so read it a turn later.
            Task { @MainActor in
                if let self, case .waiting = self.state {
                    self.closeAfterWaiting(browser)
                } else {
                    browser.close()
                }
            }
        }
    }
}

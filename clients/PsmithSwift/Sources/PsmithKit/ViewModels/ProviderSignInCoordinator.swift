import Foundation
import Observation

public enum ProviderSignInState: Sendable, Equatable {
    case idle
    /// Asking the server for the address to open.
    case starting
    /// The browser has the sign-in page. `authorizeURL` is that page, so
    /// the UI can offer to open it again.
    case waiting(authorizeURL: URL)
    /// The browser came back; the server is exchanging the code.
    case finishing
    /// The message is ready to show as it is.
    case failed(String)

    public var isInProgress: Bool {
        switch self {
        case .starting, .waiting, .finishing: return true
        case .idle, .failed: return false
        }
    }
}

/// Runs a provider sign-in from the app's side: catches the redirect on a
/// loopback listener and hands it to the server. The server does the rest
/// (see docs/design/provider-sign-in.md).
@Observable
@MainActor
public final class ProviderSignInCoordinator {
    public private(set) var state: ProviderSignInState = .idle
    /// The kind and provider of the sign-in in progress or last attempted,
    /// so a view showing several rows knows which one `state` is about.
    public private(set) var activeKind: PsmithProviderSignInKind?
    public private(set) var activeProviderID: String?

    /// Called with the provider after a sign-in lands, before `signIn`
    /// returns. `ProvidersViewModel` sets it to reload its list.
    public var onSignedIn: (@MainActor (PsmithUserModelProvider) async -> Void)?

    /// How long to wait for the browser to come back. Read when a
    /// sign-in starts. The default matches how long the server keeps the
    /// flow, so a longer wait could only end in an expired sign-in.
    public var callbackTimeout: TimeInterval

    private let client: PsmithClient
    private var listener: LoopbackCallbackListener?
    // Bumped by every signIn and cancel. A run that finds it changed has
    // been superseded and must not write state.
    private var generation = 0

    public init(client: PsmithClient, callbackTimeout: TimeInterval = LoopbackCallbackListener.defaultTimeout) {
        self.client = client
        self.callbackTimeout = callbackTimeout
    }

    /// Signs in and returns the provider. Pass `providerID` to sign an
    /// existing provider in again. `openURL` is called once with the
    /// address to show the user in a browser.
    ///
    /// Throws `CancellationError` when `cancel()` (or a newer `signIn`)
    /// ends it; any other failure is also left in `state` as `.failed`.
    @discardableResult
    public func signIn(
        kind: PsmithProviderSignInKind,
        providerID: String? = nil,
        openURL: @escaping @MainActor (URL) -> Void
    ) async throws -> PsmithUserModelProvider {
        listener?.cancel()
        generation += 1
        let run = generation
        let listener = LoopbackCallbackListener(timeout: callbackTimeout)
        self.listener = listener
        activeKind = kind
        activeProviderID = providerID
        state = .starting

        do {
            let port = try await listener.start()
            try checkCurrent(run)
            // ChatGPT accepts only the literal 127.0.0.1. OpenRouter is
            // given localhost, the loopback form its docs name.
            let host: LoopbackCallbackListener.Host = kind == .chatGPT ? .ipv4 : .localhost
            let started = try await client.modelProviders.startProviderSignIn(
                kind: kind,
                redirectURI: LoopbackCallbackListener.redirectURI(port: port, host: host),
                providerID: providerID
            )
            try checkCurrent(run)
            state = .waiting(authorizeURL: started.authorizeURL)
            openURL(started.authorizeURL)

            let target = try await listener.waitForCallback()
            try checkCurrent(run)
            state = .finishing
            // A refused sign-in goes to the server too: it turns the
            // provider's error into the message, and drops the flow.
            let provider = try await client.modelProviders.completeProviderSignIn(
                flowID: started.flowID,
                callback: "http://\(host.rawValue):\(port)\(target)"
            )
            try checkCurrent(run)
            await onSignedIn?(provider)
            try checkCurrent(run)
            self.listener = nil
            state = .idle
            return provider
        } catch {
            listener.cancel()
            guard run == generation else { throw CancellationError() }
            self.listener = nil
            if error is CancellationError || (error as? LoopbackCallbackError) == .cancelled {
                state = .idle
                throw CancellationError()
            }
            state = .failed(Self.message(for: error))
            throw error
        }
    }

    /// Stops a sign-in in progress and clears a failure. Back to `.idle`.
    public func cancel() {
        generation += 1
        listener?.cancel()
        listener = nil
        state = .idle
    }

    private func checkCurrent(_ run: Int) throws {
        if run != generation { throw CancellationError() }
    }

    /// The server writes sign-in errors for users, so an RPC message is
    /// shown without the code label `PsmithError.display` would add.
    static func message(for error: Error) -> String {
        if let listenerError = error as? LoopbackCallbackError {
            switch listenerError {
            case .timedOut:
                return "The sign-in wasn't finished in time. Start it again."
            case .bindFailed, .notStarted, .cancelled:
                return "Psmith couldn't listen for the sign-in on this device. Try again."
            }
        }
        if case let .rpc(code, message)? = error as? PsmithError,
           !message.isEmpty, code != .unavailable, code != .deadlineExceeded, code != .unknown {
            return message
        }
        return PsmithError.display(error)
    }
}

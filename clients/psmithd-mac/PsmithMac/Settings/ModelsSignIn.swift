import SwiftUI
import PsmithKit
import PsmithUI

/// Where a provider sign-in stands, as the Models pane draws it: the
/// coordinator's state and which tile or provider it belongs to.
struct ProviderSignInDisplay: Equatable {
    var state: ProviderSignInState = .idle
    var kind: PsmithProviderSignInKind?
    var providerID: String?

    @MainActor
    init(_ coordinator: ProviderSignInCoordinator) {
        state = coordinator.state
        kind = coordinator.activeKind
        providerID = coordinator.activeProviderID
    }

    init(state: ProviderSignInState, kind: PsmithProviderSignInKind?, providerID: String? = nil) {
        self.state = state
        self.kind = kind
        self.providerID = providerID
    }

    /// The state as it concerns one place: adding (`providerID` nil) or
    /// one provider's page. Anything else's sign-in reads as idle there.
    func state(for kind: PsmithProviderSignInKind, providerID: String?) -> ProviderSignInState {
        self.kind == kind && self.providerID == providerID ? state : .idle
    }
}

extension EnvironmentValues {
    /// Snapshot tests set this to draw a sign-in state without running
    /// one. Nil in the app: the pane reads the coordinator.
    @Entry var providerSignInPreview: ProviderSignInDisplay?
}

extension PsmithProviderSignInKind {
    /// The service as the copy names it.
    var serviceName: String {
        switch self {
        case .openRouter: "OpenRouter"
        case .chatGPT: "ChatGPT"
        }
    }

    var signInButtonTitle: String {
        switch self {
        case .openRouter: "Connect with OpenRouter"
        case .chatGPT: "Continue with ChatGPT"
        }
    }

    var signInNote: String {
        switch self {
        case .openRouter: "Creates a key in your OpenRouter account and saves it here."
        case .chatGPT: "Opens chatgpt.com in your browser. Psmith never sees your password."
        }
    }
}

extension PsmithUserModelProvider {
    /// Connected by a ChatGPT sign-in: plan usage, no key to edit. An
    /// OpenRouter sign-in leaves an ordinary key provider.
    var isChatGPTPlan: Bool { signIn?.knownKind == .chatGPT }
    var needsSignIn: Bool { signIn?.needsSignIn == true }
}

enum ProviderSignInLinks {
    static let chatGPTUsage = URL(string: "https://chatgpt.com/settings/usage")!
}

/// The chip on a tile or group whose provider can be connected by signing in.
struct SKSignInChip: View {
    var body: some View { SKChip(text: "Sign in", color: SK.link, fill: SK.link.opacity(0.12)) }
}

/// A sign-in in the browser: what Psmith is waiting for, and the ways out.
struct ProviderSignInWaitingRow: View {
    let kind: PsmithProviderSignInKind
    let state: ProviderSignInState
    let onOpenAgain: (URL) -> Void
    let onCancel: () -> Void

    private var message: String {
        if case .finishing = state { return "Finishing the sign-in…" }
        return "Waiting for \(kind.serviceName) in your browser…"
    }

    var body: some View {
        HStack(spacing: 10) {
            ProgressView().controlSize(.small).frame(width: 14, height: 14)
            Text(message).sk(13).frame(maxWidth: .infinity, alignment: .leading)
            if case .waiting(let url) = state {
                Button("Open it again") { onOpenAgain(url) }.skButton()
            }
            Button("Cancel", action: onCancel).skButton()
        }
        .padding(.vertical, 8)
        .padding(.horizontal, 10)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.white.opacity(0.04)))
        .accessibilityElement(children: .contain)
    }
}

/// Why a sign-in didn't land, in the provider's or the server's words.
struct ProviderSignInAlert: View {
    let message: String

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: "exclamationmark.triangle")
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(SK.red)
                .frame(width: 16, height: 16)
            Text(message).sk(13).skLineHeight(13, 1.4)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.vertical, 10)
        .padding(.horizontal, 14)
        .background(RoundedRectangle(cornerRadius: 10).fill(SK.red.opacity(0.10)))
        .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(SK.red.opacity(0.35), lineWidth: 1))
    }
}

/// The sign-in card on the add page: the button, then the waiting row in
/// its place, then the failure in the waiting row's place with the
/// button back under it to try again.
struct ProviderSignInCard: View {
    let kind: PsmithProviderSignInKind
    let state: ProviderSignInState
    let onSignIn: () -> Void
    let onOpenAgain: (URL) -> Void
    let onCancel: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if kind == .chatGPT {
                Text("Use the usage in your ChatGPT Plus or Pro plan. There is no API key.")
                    .sk(13).skLineHeight(13, 1.4)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.bottom, 12)
            }
            if state.isInProgress {
                ProviderSignInWaitingRow(kind: kind, state: state, onOpenAgain: onOpenAgain, onCancel: onCancel)
            } else {
                if case .failed(let message) = state {
                    ProviderSignInAlert(message: message).padding(.bottom, 12)
                }
                Button(kind.signInButtonTitle, action: onSignIn).skButton(.primary)
            }
            Text(kind.signInNote).sk(11.5, SK.secondary).skLineHeight(11.5, 1.35)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, 8)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(14)
    }
}

/// "or paste a key", between hairlines.
struct SKOrDivider: View {
    let text: String

    var body: some View {
        HStack(spacing: 10) {
            Rectangle().fill(SK.line).frame(height: 1)
            Text(text).sk(11.5, SK.tertiary).fixedSize()
            Rectangle().fill(SK.line).frame(height: 1)
        }
        .padding(.horizontal, 2)
        .padding(.bottom, 16)
    }
}

/// The header's state for a provider whose sign-in was rejected, where
/// the test chip sits otherwise.
struct SignInNeededChip: View {
    var body: some View {
        HStack(spacing: 6) {
            Image(systemName: "exclamationmark.triangle").font(.system(size: 11))
            Text("Sign in needed")
        }
        .sk(13, SK.orange)
        .padding(.horizontal, 12)
        .frame(height: 26)
        .background(RoundedRectangle(cornerRadius: 6).fill(SK.control))
        .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(SK.controlRing, lineWidth: 0.5))
        .fixedSize()
        .accessibilityElement(children: .combine)
    }
}

/// A ChatGPT plan provider's sign-in, on its Connection tab: whose
/// account, who pays, whether it still works, and the two ways to change it.
struct ProviderSignInGroup: View {
    let provider: PsmithUserModelProvider
    let signIn: PsmithProviderSignIn
    let busy: Bool
    let deleting: Bool
    let onSignInAgain: () -> Void
    let onDisconnect: () -> Void
    @State private var confirmingDisconnect = false
    @Environment(\.openURL) private var openURL

    var body: some View {
        SKGroup("Sign-in") {
            if let email = signIn.accountEmail, !email.isEmpty {
                SKRow("Account") { Text(email).sk(13, SK.secondary).textSelection(.enabled) }
            }
            SKRow("Paid by") {
                HStack(spacing: 8) {
                    Text("Your ChatGPT plan").sk(13)
                    Button("Manage usage") { openURL(ProviderSignInLinks.chatGPTUsage) }
                        .buttonStyle(.plain)
                        .sk(12.5, SK.link)
                }
            }
            SKRow("Status") {
                HStack(spacing: 8) {
                    SKDot(color: signIn.needsSignIn ? SK.orange : SK.green)
                    Text(signIn.needsSignIn ? "Sign in needed" : "Signed in. Psmith renews it automatically.").sk(13)
                }
            }
            if confirmingDisconnect {
                SKRawRow(vertical: 8, horizontal: 8) {
                    SKConfirmStrip(
                        question: "Disconnect \(provider.label)?",
                        detail: "Psmith forgets the sign-in and asks ChatGPT to revoke it.",
                        confirmLabel: "Disconnect",
                        onCancel: { confirmingDisconnect = false },
                        onConfirm: { confirmingDisconnect = false; onDisconnect() }
                    )
                }
            } else {
                SKRawRow {
                    HStack(spacing: 8) {
                        Spacer(minLength: 0)
                        Button("Sign in again", action: onSignInAgain).skButton().disabled(busy || deleting)
                        Button(deleting ? "Disconnecting…" : "Disconnect") { confirmingDisconnect = true }
                            .skButton(.destructive)
                            .disabled(deleting)
                    }
                }
            }
        }
    }
}

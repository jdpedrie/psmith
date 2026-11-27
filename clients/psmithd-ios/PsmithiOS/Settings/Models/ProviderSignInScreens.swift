import SwiftUI
import PsmithKit
import PsmithUI

enum ChatGPTPlan {
    static let usageURL = URL(string: "https://chatgpt.com/settings/usage")!
    static let continueLabel = "Continue with ChatGPT"
}

// MARK: - Shared pieces

/// The full-width accent button a sign-in starts from: 50pt on a connect
/// page, 44pt inside a card.
struct IKSignInButton: View {
    let title: String
    var height: CGFloat = 50
    let action: () -> Void
    @Environment(\.theme) private var theme

    var body: some View {
        Button(action: action) {
            Text(title).font(.system(size: height > 44 ? 17 : 16, weight: .semibold)).foregroundStyle(.white)
                .frame(maxWidth: .infinity).frame(height: height)
                .background(Capsule().fill(theme.accent))
                .contentShape(Capsule())
        }
        .buttonStyle(.plain)
    }
}

/// The spinner line that stands in for the sign-in button while the
/// browser has the page and while the server finishes.
struct IKSignInProgress: View {
    var height: CGFloat = 50
    @Environment(\.theme) private var theme

    var body: some View {
        HStack(spacing: 12) {
            ProgressView().tint(theme.accentInk).frame(width: 20, height: 20)
            Text("Finishing sign-in…").font(.system(size: 16)).foregroundStyle(IK.text)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(.horizontal, 14)
        .frame(minHeight: height)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Finishing sign-in")
    }
}

/// A warning triangle and a message, in the color of the warning.
struct IKSignInAlertLine: View {
    let text: String
    var color: Color = IK.red
    var textColor: Color?
    var lineHeight: CGFloat = 21

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle").font(.system(size: 13, weight: .medium))
                .foregroundStyle(color).frame(width: 15).padding(.top, 3)
                .accessibilityHidden(true)
            Text(text).font(.system(size: 15)).ikLineHeight(15, lineHeight).foregroundStyle(textColor ?? color)
                .frame(maxWidth: .infinity, alignment: .leading)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// A failed sign-in on a connect page: what went wrong and a way back in.
struct IKSignInFailure: View {
    let message: String
    let onRetry: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            IKSignInAlertLine(text: message).padding(.horizontal, 4)
            Button(action: onRetry) {
                Text("Try again").font(.system(size: 16, weight: .semibold)).foregroundStyle(IK.text)
                    .frame(maxWidth: .infinity).frame(height: 44)
                    .background(Capsule().fill(IK.wash(0.09)))
                    .contentShape(Capsule())
            }
            .buttonStyle(.plain)
            .padding(.top, 12)
        }
    }
}

/// An accent row that leaves the app for a web page.
struct IKExternalLinkRow: View {
    let title: String
    let action: () -> Void
    @Environment(\.theme) private var theme

    var body: some View {
        Button(action: action) {
            HStack(spacing: 12) {
                Text(title).font(.system(size: 16)).foregroundStyle(theme.accentInk)
                    .frame(maxWidth: .infinity, alignment: .leading)
                Image(systemName: "arrow.up.right").font(.system(size: 12, weight: .semibold))
                    .foregroundStyle(IK.chevron).accessibilityHidden(true)
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 8)
            .frame(minHeight: 44)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }
}

// MARK: - Connect ChatGPT

/// Connecting ChatGPT plan usage (boards ConnectChatGPT and
/// ConnectChatGPTWaiting). There is no key to paste: the one button opens
/// the provider's sign-in. Once signed in, the page becomes the provider's.
struct ConnectChatGPTScreen: View {
    /// A fixed phase, for rendering a state without running a sign-in.
    var preview: ProviderSignInPhase?
    @Environment(AppModel.self) private var app
    @Environment(\.providerSignInBrowser) private var browser
    @Environment(\.openURL) private var openURL
    @State private var connected: PsmithUserModelProvider?
    @State private var couldNotOpen = false

    private var phase: ProviderSignInPhase {
        if let preview { return preview }
        if couldNotOpen { return .failed(ProviderSignInPhase.couldNotOpenMessage) }
        return app.providers.providerSignIn.phase(kind: .chatGPT, providerID: nil)
    }

    var body: some View {
        if let connected {
            ModelsProviderScreen(provider: connected)
        } else {
            form
        }
    }

    private var form: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                Text("Use the usage in your ChatGPT Plus or Pro plan. There is no API key.")
                    .font(.system(size: 15)).ikLineHeight(15, 21).foregroundStyle(IK.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(EdgeInsets(top: 4, leading: 4, bottom: 0, trailing: 4))

                switch phase {
                case .idle:
                    IKSignInButton(title: ChatGPTPlan.continueLabel, action: start).padding(.top, 16)
                    opensNote
                case .working:
                    IKGroup { IKSignInProgress() }.padding(.top, 16)
                    opensNote
                case .failed(let message):
                    IKSignInFailure(message: message, onRetry: start).padding(.top, 14)
                }

                IKPageHead(text: "What plan usage can’t do")
                IKGroup {
                    IKRow("No temperature or output-length settings")
                    IKRow("No image generation or file uploads")
                    IKExternalLinkRow(title: "Manage usage at chatgpt.com/settings/usage") { openURL(ChatGPTPlan.usageURL) }
                }
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 24)
        }
        .ikSettingsPage("ChatGPT")
        .onDisappear {
            // A failure belongs to the visit that saw it.
            if case .failed = app.providers.providerSignIn.phase(kind: .chatGPT, providerID: nil) {
                app.providers.providerSignIn.cancel()
            }
        }
    }

    private var opensNote: some View {
        Text("Opens chatgpt.com. Psmith never sees your password.")
            .font(.system(size: 13)).ikLineHeight(13, 18).foregroundStyle(IK.tertiary)
            .multilineTextAlignment(.center)
            .frame(maxWidth: .infinity)
            .fixedSize(horizontal: false, vertical: true)
            .padding(EdgeInsets(top: 10, leading: 4, bottom: 0, trailing: 4))
    }

    private func start() {
        couldNotOpen = false
        Task {
            switch await app.providers.providerSignIn.run(kind: .chatGPT, in: browser ?? AuthSessionBrowser.shared) {
            case .signedIn(let provider): connected = provider
            case .couldNotOpen: couldNotOpen = true
            case .cancelled, .failed: break
            }
        }
    }
}

// MARK: - Sign-in on a key page

/// The top of a provider's key page when it can also be connected by
/// signing in (board ConnectOpenRouter): the button, then the key fields
/// under "Or paste a key".
struct ProviderKeySignIn: View {
    let name: String
    let kind: PsmithProviderSignInKind
    var preview: ProviderSignInPhase?
    /// Called with the provider once the sign-in has saved it.
    let onSignedIn: (PsmithUserModelProvider) -> Void
    @Environment(AppModel.self) private var app
    @Environment(\.providerSignInBrowser) private var browser
    @State private var couldNotOpen = false

    private var phase: ProviderSignInPhase {
        if let preview { return preview }
        if couldNotOpen { return .failed(ProviderSignInPhase.couldNotOpenMessage) }
        return app.providers.providerSignIn.phase(kind: kind, providerID: nil)
    }

    var body: some View {
        VStack(spacing: 0) {
            switch phase {
            case .idle:
                IKSignInButton(title: "Connect with \(name)", action: start)
                note
            case .working:
                IKGroup { IKSignInProgress() }
                note
            case .failed(let message):
                IKSignInFailure(message: message, onRetry: start)
            }
        }
        .padding(.top, 4)
        .onDisappear {
            if case .failed = app.providers.providerSignIn.phase(kind: kind, providerID: nil) {
                app.providers.providerSignIn.cancel()
            }
        }
    }

    private var note: some View {
        Text("Creates a key in your \(name) account and saves it here.")
            .font(.system(size: 13)).ikLineHeight(13, 18).foregroundStyle(IK.tertiary)
            .multilineTextAlignment(.center)
            .frame(maxWidth: .infinity)
            .fixedSize(horizontal: false, vertical: true)
            .padding(EdgeInsets(top: 10, leading: 4, bottom: 0, trailing: 4))
    }

    private func start() {
        couldNotOpen = false
        Task {
            switch await app.providers.providerSignIn.run(kind: kind, in: browser ?? AuthSessionBrowser.shared) {
            case .signedIn(let provider): onSignedIn(provider)
            case .couldNotOpen: couldNotOpen = true
            case .cancelled, .failed: break
            }
        }
    }
}

// MARK: - A signed-in provider

/// Leads a signed-out ChatGPT provider's page (board
/// ProviderChatGPTSignedOut).
struct ProviderSignedOutCard: View {
    let phase: ProviderSignInPhase
    let onSignIn: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            IKSignInAlertLine(text: "ChatGPT signed this provider out. Sign in again to keep using it.",
                              color: IK.orange, textColor: IK.text, lineHeight: 20)
            if phase == .working {
                IKSignInProgress(height: 44).padding(.horizontal, -14).padding(.top, 10)
            } else {
                IKSignInButton(title: ChatGPTPlan.continueLabel, height: 44, action: onSignIn).padding(.top, 10)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .background(RoundedRectangle(cornerRadius: 14).fill(IK.orange.opacity(0.08)))
        .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(IK.orange.opacity(0.4), lineWidth: 1.5))
    }
}

/// The sign-in part of a ChatGPT provider's page (boards ProviderChatGPT
/// and ProviderChatGPTSignedOut): who is signed in, signing in again, and
/// disconnecting with the confirm in place.
struct ProviderPlanSignIn: View {
    let provider: PsmithUserModelProvider
    let signIn: PsmithProviderSignIn
    let phase: ProviderSignInPhase
    @Binding var confirmingDisconnect: Bool
    let onSignIn: () -> Void
    let onDisconnect: () -> Void
    @Environment(\.openURL) private var openURL
    @Environment(\.theme) private var theme

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            IKPageHead(text: "Sign-in")
            IKGroup {
                if let email = signIn.accountEmail { IKRow("Account", value: email) }
                IKRow("Paid by", value: "Your ChatGPT plan")
                IKExternalLinkRow(title: "Manage usage") { openURL(ChatGPTPlan.usageURL) }
                IKRow(title: "Status") {
                    HStack(spacing: 6) {
                        Circle().fill(signIn.needsSignIn ? IK.orange : IK.green).frame(width: 7, height: 7)
                        Text(signIn.needsSignIn ? "Sign in needed" : "Signed in")
                            .font(.system(size: 15)).foregroundStyle(IK.secondary)
                    }
                }
                .accessibilityElement(children: .combine)
            }

            IKGroup {
                Button(action: onSignIn) {
                    IKRow(title: "Sign in again", titleColor: theme.accentInk) {
                        if phase == .working { ProgressView().controlSize(.small) }
                    }
                }
                .buttonStyle(.plain)
                .disabled(phase == .working)
                if !confirmingDisconnect {
                    Button { withAnimation(.snappy) { confirmingDisconnect = true } } label: {
                        IKRow("Disconnect", titleColor: IK.red)
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(.top, 18)

            if case .failed(let message) = phase {
                IKSignInAlertLine(text: message).padding(.horizontal, 4).padding(.top, 10)
            }
            if confirmingDisconnect {
                IKConfirmCard(question: "Disconnect \(provider.label)?",
                              detail: "Psmith forgets the sign-in and asks ChatGPT to revoke it.",
                              confirmLabel: "Disconnect",
                              onCancel: { withAnimation(.snappy) { confirmingDisconnect = false } },
                              onConfirm: onDisconnect)
                    .padding(.top, 8)
            }
        }
    }
}

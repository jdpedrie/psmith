import SwiftUI
import UIKit
import XCTest
@testable import PsmithiOS
@testable import PsmithKit
import PsmithUI

/// A browser that can't show anything.
@MainActor
private final class DeadBrowser: ProviderSignInBrowser {
    private(set) var asked = 0
    private(set) var closes = 0
    func open(_ url: URL, onUserClose: @escaping @MainActor () -> Void) -> Bool {
        asked += 1
        return false
    }
    func close() { closes += 1 }
}

/// A provider sign-in run from a screen, with the real coordinator and
/// loopback listener, a played browser, and a fake psmithd standing in
/// for the server's half. And a message's file attachment.
@MainActor
final class SignInAndAttachmentFakeTests: FakeServerCase {
    private let browser = FakeSignInBrowser()

    /// Answers a start with a sign-in page that redirects straight back
    /// to the app's listener, as a provider does once the user approves.
    private func serveSignIn(query: String = "code=abc&state=xyz") {
        fake.on("ModelProvidersService/StartProviderSignIn") { body in
            let req = (try? Psmith_V1_StartProviderSignInRequest(serializedBytes: body)) ?? .init()
            return .message(Psmith_V1_StartProviderSignInResponse.with {
                $0.flowID = "flow-1"
                $0.authorizeURL = "\(req.redirectUri)?\(query)"
                $0.redirectUri = req.redirectUri
            })
        }
        fake.on("ModelProvidersService/CompleteProviderSignIn", .message(Psmith_V1_CompleteProviderSignInResponse.with {
            $0.provider = .with {
                $0.id = "prov-or"; $0.label = "OpenRouter"; $0.type = "openai-compatible"
                $0.signIn = .with { $0.kind = "openrouter" }
            }
        }))
    }

    func testASignInThroughTheBrowserEndsSignedInAndClosesIt() async throws {
        serveSignIn()
        app.providers.providerSignIn.callbackTimeout = 10
        let outcome = await app.providers.providerSignIn.run(kind: .openRouter, in: browser)
        guard case .signedIn(let provider) = outcome else {
            return XCTFail("\(outcome), \(app.providers.providerSignIn.state), browser \(browser.lastLoad)")
        }
        XCTAssertEqual(provider.id, "prov-or")
        XCTAssertEqual(browser.opened.count, 1)
        XCTAssertFalse(browser.isOpen, "the browser stayed up after the redirect was caught")
        XCTAssertEqual(app.providers.providerSignIn.phase(kind: .openRouter, providerID: nil), .idle)

        let start: Psmith_V1_StartProviderSignInRequest = try XCTUnwrap(fake.last("ModelProvidersService/StartProviderSignIn"))
        XCTAssertEqual(start.kind, "openrouter")
        XCTAssertTrue(start.redirectUri.hasPrefix("http://localhost:"), start.redirectUri)
        XCTAssertFalse(start.hasProviderID)
        let done: Psmith_V1_CompleteProviderSignInRequest = try XCTUnwrap(fake.last("ModelProvidersService/CompleteProviderSignIn"))
        XCTAssertEqual(done.flowID, "flow-1")
        XCTAssertTrue(done.callback.hasPrefix(start.redirectUri), "the callback isn't the redirect the server was given: \(done.callback)")
        XCTAssertTrue(done.callback.contains("code=abc"), done.callback)
    }

    func testSigningInAgainNamesTheProviderAndUsesTheLiteralLoopback() async throws {
        serveSignIn()
        app.providers.providerSignIn.callbackTimeout = 10
        let outcome = await app.providers.providerSignIn.run(kind: .chatGPT, providerID: "prov-gpt", in: browser)
        guard case .signedIn = outcome else { return XCTFail("\(outcome), browser \(browser.lastLoad)") }
        let start: Psmith_V1_StartProviderSignInRequest = try XCTUnwrap(fake.last("ModelProvidersService/StartProviderSignIn"))
        XCTAssertEqual(start.kind, "chatgpt")
        XCTAssertEqual(start.providerID, "prov-gpt")
        XCTAssertTrue(start.redirectUri.hasPrefix("http://127.0.0.1:"), "ChatGPT accepts only the literal address: \(start.redirectUri)")
    }

    func testClosingTheBrowserWhileWaitingCancelsQuietly() async throws {
        serveSignIn()
        browser.mode = .stalls
        let coordinator = app.providers.providerSignIn
        let run = Task { await coordinator.run(kind: .chatGPT, providerID: "prov-gpt", in: self.browser) }
        await waitFor("the browser never opened") { self.browser.isOpen }
        XCTAssertEqual(coordinator.phase(kind: .chatGPT, providerID: "prov-gpt"), .working)
        XCTAssertEqual(coordinator.phase(kind: .chatGPT, providerID: nil), .idle, "another screen's sign-in showed as this one's")
        XCTAssertEqual(coordinator.phase(kind: .openRouter, providerID: "prov-gpt"), .idle)

        browser.userCloses()
        let outcome = await run.value
        guard case .cancelled = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(coordinator.phase(kind: .chatGPT, providerID: "prov-gpt"), .idle)
        XCTAssertEqual(fake.count("ModelProvidersService/CompleteProviderSignIn"), 0)
    }

    func testABrowserThatCannotOpenIsReportedAsSuch() async throws {
        serveSignIn()
        let dead = DeadBrowser()
        let outcome = await app.providers.providerSignIn.run(kind: .openRouter, in: dead)
        guard case .couldNotOpen = outcome else { return XCTFail("\(outcome)") }
        XCTAssertEqual(dead.asked, 1)
        XCTAssertGreaterThanOrEqual(dead.closes, 1)
        XCTAssertEqual(app.providers.providerSignIn.phase(kind: .openRouter, providerID: nil), .idle)
        XCTAssertEqual(fake.count("ModelProvidersService/CompleteProviderSignIn"), 0)
    }

    func testAServerThatRefusesTheStartFailsWithItsMessage() async throws {
        fake.on("ModelProvidersService/StartProviderSignIn",
                .failure(code: "failed_precondition", message: "OpenRouter sign-in isn't configured on this server"))
        let outcome = await app.providers.providerSignIn.run(kind: .openRouter, in: browser)
        guard case .failed = outcome else { return XCTFail("\(outcome)") }
        XCTAssertTrue(browser.opened.isEmpty, "a browser opened for a sign-in that never started")
        XCTAssertEqual(app.providers.providerSignIn.phase(kind: .openRouter, providerID: nil),
                       .failed("OpenRouter sign-in isn't configured on this server"))
    }

    func testARefusedSignInGoesToTheServerAndShowsItsAnswer() async throws {
        serveSignIn(query: "error=access_denied")
        fake.on("ModelProvidersService/CompleteProviderSignIn", .failure(code: "permission_denied", message: "You declined the sign-in."))
        app.providers.providerSignIn.callbackTimeout = 10
        let outcome = await app.providers.providerSignIn.run(kind: .openRouter, in: browser)
        guard case .failed = outcome else { return XCTFail("\(outcome), browser \(browser.lastLoad)") }
        let done: Psmith_V1_CompleteProviderSignInRequest = try XCTUnwrap(fake.last("ModelProvidersService/CompleteProviderSignIn"))
        XCTAssertTrue(done.callback.contains("error=access_denied"))
        XCTAssertEqual(app.providers.providerSignIn.phase(kind: .openRouter, providerID: nil), .failed("You declined the sign-in."))
        XCTAssertFalse(browser.isOpen)
    }

    // MARK: Attachments

    private func attachment(_ id: String = "file-1", kind: String = "document", mime: String = "application/pdf",
                            name: String? = "report.pdf", size: Int64 = 1_258_291) -> PsmithMessageAttachment {
        PsmithMessageAttachment(fileID: id, kind: kind, mimeType: mime, sha256: "", originalFilename: name,
                                roleHint: "", sizeBytes: size)
    }

    private var attachmentsDir: URL {
        FileManager.default.temporaryDirectory.appendingPathComponent("psmith-attachments", isDirectory: true)
    }

    func testTappingAnAttachmentDownloadsItUnderItsOwnName() async throws {
        let dest = attachmentsDir.appendingPathComponent("report.pdf")
        try? FileManager.default.removeItem(at: dest)
        fake.on("FilesService/GetFileURL", .message(Psmith_V1_GetFileURLResponse.with { $0.url = "/files/signed/file-1" }))
        fake.serveFile("/files/signed/file-1", Data("%PDF-1.7 test".utf8))
        page { MessageAttachmentChip(attachment: attachment()) }
        await waitForLabel("report.pdf, ")
        let label = try XCTUnwrap(labels().first { $0.hasPrefix("report.pdf, ") }, "\(labels())")
        XCTAssertTrue(label.hasSuffix(". Tap to preview."), label)
        XCTAssertTrue(label.contains("MB"), "the size reads in megabytes: \(label)")

        await press(label)
        await waitForCall("FilesService/GetFileURL")
        let req: Psmith_V1_GetFileURLRequest = try XCTUnwrap(fake.last("FilesService/GetFileURL"))
        XCTAssertEqual(req.fileID, "file-1")
        await waitFor("the file never landed") { FileManager.default.fileExists(atPath: dest.path) }
        XCTAssertEqual(try Data(contentsOf: dest), Data("%PDF-1.7 test".utf8))
        try? FileManager.default.removeItem(at: dest)
    }

    /// Quick Look picks a renderer by extension, so a file with no name
    /// gets one from its type.
    func testANamelessAttachmentIsSavedWithAnExtensionFromItsType() async throws {
        let cases: [(String, String, String, String)] = [
            ("f-pdf", "document", "application/pdf", "pdf"), ("f-mp3", "audio", "audio/mpeg", "mp3"),
            ("f-wav", "audio", "audio/x-wav", "wav"), ("f-m4a", "audio", "audio/mp4", "m4a"),
            ("f-aac", "audio", "audio/aac", "aac"), ("f-ogg", "audio", "audio/ogg", "ogg"),
            ("f-flac", "audio", "audio/flac", "flac"), ("f-mp4", "video", "video/mp4", "mp4"),
            ("f-mov", "video", "video/quicktime", "mov"), ("f-m4v", "video", "video/x-m4v", "m4v"),
            ("f-webm", "video", "video/webm", "webm"), ("f-csv", "document", "text/csv", "csv"),
            ("f-odd", "other", "weird", "bin"),
        ]
        for (id, kind, mime, ext) in cases {
            let dest = attachmentsDir.appendingPathComponent("\(id).\(ext)")
            try? FileManager.default.removeItem(at: dest)
            fake.on("FilesService/GetFileURL", .message(Psmith_V1_GetFileURLResponse.with { $0.url = "/files/signed/\(id)" }))
            fake.serveFile("/files/signed/\(id)", Data(id.utf8))
            page { MessageAttachmentChip(attachment: attachment(id, kind: kind, mime: mime, name: nil, size: 2_048)) }
            await waitForLabel(". Tap to preview.")
            let label = try XCTUnwrap(labels().first { $0.hasSuffix(". Tap to preview.") }, "\(labels())")
            await press(label)
            await waitFor("\(mime) wasn't saved as .\(ext)") { FileManager.default.fileExists(atPath: dest.path) }
            try? FileManager.default.removeItem(at: dest)
        }
    }

    func testANamelessAttachmentIsNamedForItsKind() async throws {
        let cases: [(String, String, String)] = [
            ("document", "application/pdf", "PDF"), ("document", "text/plain", "Document"),
            ("audio", "audio/mpeg", "Audio"), ("video", "video/mp4", "Video"), ("archive", "application/zip", "File"),
        ]
        for (kind, mime, name) in cases {
            page { MessageAttachmentChip(attachment: attachment(kind: kind, mime: mime, name: nil, size: 512)) }
            await waitForLabel(". Tap to preview.")
            XCTAssertTrue(labels().contains { $0.hasPrefix("\(name), ") }, "\(kind) \(mime) should read “\(name)”. \(labels())")
        }
        page { MessageAttachmentChip(attachment: attachment(kind: "audio", mime: "audio/mpeg", name: "", size: 512)) }
        await waitForLabel(". Tap to preview.")
        XCTAssertTrue(labels().contains { $0.hasPrefix("Audio, ") }, "an empty filename is no filename")
    }

    func testAnAttachmentThatFailsToDownloadOffersARetry() async throws {
        fake.on("FilesService/GetFileURL", .unavailable("files are offline"))
        page { MessageAttachmentChip(attachment: attachment()) }
        await waitForLabel("report.pdf, ")
        let label = try XCTUnwrap(labels().first { $0.hasPrefix("report.pdf, ") })
        await press(label)
        await waitForLabel("Couldn't load. Tap to retry.")

        let dest = attachmentsDir.appendingPathComponent("report.pdf")
        try? FileManager.default.removeItem(at: dest)
        fake.on("FilesService/GetFileURL", .message(Psmith_V1_GetFileURLResponse.with { $0.url = "/files/signed/file-1" }))
        fake.serveFile("/files/signed/file-1", Data("ok".utf8))
        await press(try XCTUnwrap(labels().first { $0.hasPrefix("report.pdf, ") }))
        await waitFor("the retry never downloaded") { FileManager.default.fileExists(atPath: dest.path) }
        await waitFor("the failure stayed after a good retry") { !self.hasText("Couldn't load.") }
        try? FileManager.default.removeItem(at: dest)
    }
}

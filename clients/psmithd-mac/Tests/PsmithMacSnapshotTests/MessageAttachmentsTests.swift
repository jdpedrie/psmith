import Testing
import AppKit
import SwiftUI
import SwiftProtobuf
@testable import PsmithMac
import PsmithKit
import PsmithUI

/// What a sent message's attachments do in the transcript: an image is a
/// thumbnail that opens as a page in the reading column, a file is a
/// chip. The image's address comes from a fake server and its bytes from
/// a file the test wrote, so nothing leaves the test process and nothing
/// opens outside it.
@Suite(.serialized)
@MainActor
struct MessageAttachmentsTests {
    // MARK: Fixtures

    /// A solid red PNG twice as wide as it is tall, in a folder of its own.
    private static func writeImage() throws -> (folder: URL, file: URL) {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("psmith-attachments-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 200, pixelsHigh: 100, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        NSColor(deviceRed: 1, green: 0, blue: 0, alpha: 1).setFill()
        NSRect(x: 0, y: 0, width: 200, height: 100).fill()
        NSGraphicsContext.restoreGraphicsState()
        let file = folder.appendingPathComponent("red.png")
        try rep.representation(using: .png, properties: [:])!.write(to: file)
        return (folder, file)
    }

    private static func attachment(_ id: String = "file-1", kind: String = "image", name: String? = "sunset.png", size: Int64 = 2_048) -> PsmithMessageAttachment {
        PsmithMessageAttachment(fileID: id, kind: kind, mimeType: kind == "image" ? "image/png" : "application/octet-stream",
                                sha256: "0", originalFilename: name, roleHint: "user_supplied", sizeBytes: size)
    }

    private static func serve(_ backend: FakeBackend, url: String, gate: Locked<Bool> = Locked(true)) {
        backend.on("FilesService/GetFileURL") { (_: Psmith_V1_GetFileURLRequest) in
            while !gate.value { Thread.sleep(forTimeInterval: 0.02) }
            var out = Psmith_V1_GetFileURLResponse()
            out.url = url
            return out
        }
    }

    private static func isRed(_ c: NSColor?) -> Bool {
        guard let c else { return false }
        return c.redComponent > 0.8 && c.greenComponent < 0.4 && c.blueComponent < 0.3
    }

    private func mountThumb(_ world: BenchWorld, _ attachment: PsmithMessageAttachment, messageID: String = "msg-7") async -> Bench {
        await world.mount(MessageAttachmentImageMac(attachment: attachment, messageID: messageID).padding(20).shellStage(),
                          size: CGSize(width: 180, height: 180))
    }

    // MARK: The thumbnail

    @Test
    func aSentImageLoadsItsThumbnailAndAClickOpensItAsAPage() async throws {
        let (folder, file) = try Self.writeImage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let backend = try FakeBackend()
        defer { backend.stop() }
        let gate = Locked(false)
        defer { gate.value = true }
        Self.serve(backend, url: file.absoluteString, gate: gate)
        let world = BenchWorld(backend: backend)
        let bench = await mountThumb(world, Self.attachment())
        defer { bench.close() }
        let thumb = try #require(bench.control("sunset.png"))

        // Until the address arrives there is nothing to open.
        await bench.click(thumb)
        #expect(world.navigator.page == nil)
        #expect(!Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 90))))

        gate.value = true
        await bench.waitFor("the thumbnail never drew the image") { Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 90))) }
        #expect(backend.requests("FilesService/GetFileURL", as: Psmith_V1_GetFileURLRequest.self).map(\.fileID) == ["file-1"])
        // The image fills the square: its sides are cropped, not letterboxed.
        #expect(Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 30))))
        #expect(Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 150))))
        bench.snapshot("thumbnail")

        await bench.click(try #require(bench.control("sunset.png")))
        #expect(world.navigator.page == .image(messageID: "msg-7", fileID: "file-1", filename: "sunset.png"))
    }

    @Test
    func anImageWithNoNameIsCalledImageAndOpensThroughAccessibilityToo() async throws {
        let (folder, file) = try Self.writeImage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, url: file.absoluteString)
        let world = BenchWorld(backend: backend)
        let bench = await mountThumb(world, Self.attachment("file-9", name: nil), messageID: "msg-2")
        defer { bench.close() }
        await bench.waitFor("the thumbnail never drew the image") { Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 90))) }
        await bench.press(try #require(bench.control("Image")))
        #expect(world.navigator.page == .image(messageID: "msg-2", fileID: "file-9", filename: "Image"))
    }

    @Test
    func anImageTheServerWontAddressShowsAWarningAndDoesNotOpen() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.fail("FilesService/GetFileURL", code: "not_found", "no such file")
        let world = BenchWorld(backend: backend)
        let bench = await mountThumb(world, Self.attachment())
        defer { bench.close() }
        await bench.waitFor("the address was never asked for") { backend.count("FilesService/GetFileURL") == 1 }
        await bench.pump(0.4)
        bench.snapshot("thumbnail-failed")
        await bench.click(try #require(bench.control("sunset.png")))
        #expect(world.navigator.page == nil, "there is no image to show on a page")
    }

    @Test
    func anAddressThatLeadsNowhereShowsTheWarningInTheThumbnail() async throws {
        let (folder, file) = try Self.writeImage()
        try FileManager.default.removeItem(at: file)
        defer { try? FileManager.default.removeItem(at: folder) }
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, url: file.absoluteString)
        let world = BenchWorld(backend: backend)
        let bench = await mountThumb(world, Self.attachment())
        defer { bench.close() }
        await bench.waitFor("the address was never asked for") { backend.count("FilesService/GetFileURL") == 1 }
        await bench.pump(0.8)
        #expect(!Self.isRed(bench.pixel(at: CGPoint(x: 90, y: 90))))
        bench.snapshot("thumbnail-broken")
    }

    // MARK: File chips

    @Test
    func aFileChipShowsItsNameAndSizeAndFallsBackToItsKind() async {
        let chips: [PsmithMessageAttachment] = [
            Self.attachment("f1", kind: "document", name: "Quarterly report, final draft (reviewed by finance).pdf", size: 1_500_000),
            Self.attachment("f2", kind: "document", name: nil, size: 12_000),
            Self.attachment("f3", kind: "audio", name: nil, size: 3_400_000),
            Self.attachment("f4", kind: "video", name: nil, size: 48_000_000),
            Self.attachment("f5", kind: "archive", name: nil, size: 512),
        ]
        let bench = await BenchWorld().mount(
            VStack(alignment: .leading, spacing: 8) { ForEach(chips) { MessageAttachmentChipMac(attachment: $0) } }
                .padding(20).shellStage(),
            size: CGSize(width: 300, height: 290))
        defer { bench.close() }
        #expect(bench.has("Quarterly report, final draft (reviewed by finance).pdf"))
        #expect(bench.has("1.5 MB"))
        #expect(bench.has("Document") && bench.has("12 KB"))
        #expect(bench.has("Audio") && bench.has("3.4 MB"))
        #expect(bench.has("Video") && bench.has("48 MB"))
        #expect(bench.has("File") && bench.has("512 bytes"), "an unknown kind is a plain file")
        bench.snapshot("chips")
    }

    // MARK: The image page

    private struct PageHost: View {
        let fileID: String
        @State var backs = 0
        var body: some View {
            ImagePage(fileID: fileID, filename: "sunset.png", back: { backs += 1 }, backTitle: "Trip to Lisbon")
                .overlay(alignment: .bottomLeading) {
                    Color.clear.frame(width: 1, height: 1).accessibilityElement().accessibilityLabel("backs \(backs)")
                }
        }
    }

    @Test
    func theImagePageFitsTheImageZoomsOnADoubleClickAndItsBreadcrumbGoesBack() async throws {
        let (folder, file) = try Self.writeImage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let backend = try FakeBackend()
        defer { backend.stop() }
        let gate = Locked(false)
        defer { gate.value = true }
        Self.serve(backend, url: file.absoluteString, gate: gate)
        let world = BenchWorld(backend: backend)
        let bench = await world.mount(PageHost(fileID: "file-1"), size: CGSize(width: 700, height: 500))
        defer { bench.close() }
        #expect(bench.has("sunset.png"))
        #expect(bench.has("Double-click to zoom · Escape to go back"))
        #expect(bench.has("In progress"), "a spinner while the address is on its way")

        gate.value = true
        let center = CGPoint(x: 350, y: 265)
        let above = CGPoint(x: 350, y: 80)
        await bench.waitFor("the page never drew the image") { Self.isRed(bench.pixel(at: center)) }
        #expect(backend.requests("FilesService/GetFileURL", as: Psmith_V1_GetFileURLRequest.self).map(\.fileID) == ["file-1"])
        #expect(!bench.has("In progress"))
        #expect(!Self.isRed(bench.pixel(at: above)), "fitted: a wide image leaves black above it")
        #expect(Self.isRed(bench.pixel(at: CGPoint(x: 40, y: 265))), "and reaches the pane's sides")
        bench.snapshot("page")

        await bench.click(at: center, count: 2)
        await bench.waitFor("a double-click never zoomed the image") { Self.isRed(bench.pixel(at: above)) }
        await bench.click(at: center, count: 2)
        await bench.waitFor("a second double-click never zoomed back") { !Self.isRed(bench.pixel(at: above)) }

        #expect(bench.has("backs 0"))
        await bench.click("Trip to Lisbon")
        #expect(bench.has("backs 1"))
    }

    @Test
    func theImagePageSaysWhenTheImageCantBeLoaded() async throws {
        let backend = try FakeBackend()
        defer { backend.stop() }
        backend.fail("FilesService/GetFileURL", code: "not_found", "no such file")
        let refused = await BenchWorld(backend: backend).mount(PageHost(fileID: "file-1"), size: CGSize(width: 700, height: 500))
        await refused.waitForLabel("Couldn’t load the image")
        #expect(!refused.has("In progress"))
        refused.snapshot("page-failed")
        refused.close()

        // The address resolves but nothing is behind it.
        let (folder, file) = try Self.writeImage()
        try FileManager.default.removeItem(at: file)
        defer { try? FileManager.default.removeItem(at: folder) }
        Self.serve(backend, url: file.absoluteString)
        let broken = await BenchWorld(backend: backend).mount(PageHost(fileID: "file-2"), size: CGSize(width: 700, height: 500))
        defer { broken.close() }
        await broken.waitForLabel("Couldn’t load the image")
    }

    @Test
    func theConversationsImagePageNamesTheConversationAndEscapeGoesBack() async throws {
        let (folder, file) = try Self.writeImage()
        defer { try? FileManager.default.removeItem(at: folder) }
        let backend = try FakeBackend()
        defer { backend.stop() }
        Self.serve(backend, url: file.absoluteString)
        let world = BenchWorld(backend: backend)
        world.convos.conversations = [SnapshotFixtures.conversation(title: "Trip to Lisbon")]
        let model = SnapshotStubs.makeConversationViewModel(conversation: SnapshotFixtures.conversation(title: "Trip to Lisbon"), client: world.app.client)
        let page = ConversationPage.image(messageID: "msg-7", fileID: "file-1", filename: "sunset.png")
        world.navigator.page = page
        let bench = await world.mount(ConversationPageView(page: page, model: model), size: CGSize(width: 700, height: 500))
        defer { bench.close() }
        #expect(bench.has("Trip to Lisbon"))
        #expect(bench.has("sunset.png"))
        await bench.waitFor("the page never drew the image") { Self.isRed(bench.pixel(at: CGPoint(x: 350, y: 265))) }
        await bench.escape()
        #expect(world.navigator.page == nil)
    }
}

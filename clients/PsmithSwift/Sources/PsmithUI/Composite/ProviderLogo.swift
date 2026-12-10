import SwiftUI
import PsmithKit

#if canImport(AppKit) && !targetEnvironment(macCatalyst)
import AppKit
typealias PsmithPlatformImage = NSImage
#elseif canImport(UIKit)
import UIKit
typealias PsmithPlatformImage = UIImage
#endif

/// SwiftUI view that renders a provider logo by slug, falling back to a
/// generic icon when the slug is empty or the asset is missing.
///
/// The slug names a SVG file under `PsmithUI/Resources/Logos/`. LobeHub
/// authoring convention: monochrome icons use `fill="currentColor"` so
/// they tint to the surrounding foreground style; colored variants
/// (`qwen-color`) render at their authored palette regardless of
/// `foregroundStyle`.
///
/// macOS 14+ NSImage + iOS 13+ UIImage decode SVG natively, so we load
/// the resource URL and hand the bytes through. Failures (missing file,
/// decode error) fall back silently to the generic icon — there is no
/// error state worth showing to the user for a logo lookup.
public struct ProviderLogo: View {
    let slug: String?
    var size: CGFloat = 24

    public init(slug: String?, size: CGFloat = 24) {
        self.slug = slug
        self.size = size
    }

    public var body: some View {
        if let img = Self.image(for: slug) {
            #if canImport(AppKit) && !targetEnvironment(macCatalyst)
            Image(nsImage: img)
                .resizable()
                .interpolation(.high)
                .scaledToFit()
                .frame(width: size, height: size)
            #elseif canImport(UIKit)
            Image(uiImage: img)
                .resizable()
                .interpolation(.high)
                .scaledToFit()
                .frame(width: size, height: size)
            #endif
        } else {
            // Fallback: SF Symbols globe — neutral placeholder used by
            // the "Custom" template tile and any preset whose slug
            // didn't resolve to a bundled SVG.
            Image(systemName: "globe")
                .scaledFont(size: size * 0.7, weight: .regular)
                .foregroundStyle(.secondary)
                .frame(width: size, height: size)
        }
    }

    /// The logo slug for a configured provider: the one lookup every
    /// surface on both apps goes through. Only templates carry a slug on
    /// the wire; a configured provider has its driver type and, for
    /// openai-compatible ones, a preset. The harness drivers wear their
    /// vendor's mark. Preset ids double as slugs except ChatGPT, which
    /// wears OpenAI's, and Qwen, whose only mark is the color one.
    public static func slug(type: String?, presetID: String?) -> String? {
        switch type {
        case "anthropic", "claude-code-subprocess": return "anthropic"
        case "google": return "google"
        case "codex-app-server": return "openai"
        case "openai-compatible":
            switch presetID {
            case "chatgpt": return "openai"
            case "qwen": return "qwen-color"
            default: return presetID
            }
        default: return nil
        }
    }

    /// The logo slug for a configured provider, including one saved
    /// without a preset id whose endpoint or catalog id says whose it is.
    public static func slug(for provider: PsmithUserModelProvider) -> String? {
        slug(type: provider.type, presetID: provider.markPresetID)
    }

    /// True when a bundled mark exists for the slug.
    public static func hasMark(_ slug: String?) -> Bool { image(for: slug) != nil }

    #if canImport(AppKit) && !targetEnvironment(macCatalyst)
    /// The mark as an image, for places that take only an `Image` (menu
    /// items). Nil when there is no bundled mark.
    ///
    /// An NSMenu draws an item's image at the image's own size, and the
    /// SVGs are authored larger than a menu row, so this is a 16pt copy.
    public static func menuImage(_ slug: String?) -> Image? {
        menuNSImage(slug).map { Image(nsImage: $0) }
    }

    /// The 16pt copy `menuImage` wraps. Template marks stay templates, so
    /// the menu tints them with its text.
    public static func menuNSImage(_ slug: String?) -> NSImage? {
        guard let slug, let source = image(for: slug) else { return nil }
        let key = slug as NSString
        if let cached = menuCache.object(forKey: key) { return cached }
        let side: CGFloat = 16
        let natural = source.size
        let scale = natural.width > 0 && natural.height > 0 ? min(side / natural.width, side / natural.height) : 1
        let fitted = NSSize(width: natural.width * scale, height: natural.height * scale)
        let sized = NSImage(size: NSSize(width: side, height: side), flipped: false) { rect in
            source.draw(in: NSRect(x: rect.midX - fitted.width / 2, y: rect.midY - fitted.height / 2,
                                   width: fitted.width, height: fitted.height))
            return true
        }
        sized.isTemplate = source.isTemplate
        menuCache.setObject(sized, forKey: key)
        return sized
    }

    private static let menuCache = NSCache<NSString, NSImage>()
    #elseif canImport(UIKit)
    /// The mark as an image, for places that take only an `Image` (menu
    /// items). Nil when there is no bundled mark.
    public static func menuImage(_ slug: String?) -> Image? {
        image(for: slug).map { Image(uiImage: $0) }
    }
    #endif

    /// Cache: bundle resource lookups + image decode are not free, and
    /// the picker re-renders on every pill mouseover. Keyed by slug; the
    /// values live for the process lifetime (13 entries max — bounded).
    private static let cache = NSCache<NSString, PsmithPlatformImage>()

    private static func image(for slug: String?) -> PsmithPlatformImage? {
        guard let slug, !slug.isEmpty else { return nil }
        let key = slug as NSString
        if let cached = cache.object(forKey: key) { return cached }

        let isColorVariant = slug.hasSuffix("-color")

        #if canImport(AppKit) && !targetEnvironment(macCatalyst)
        // Mac: NSImage decodes SVG natively.
        guard let url = Bundle.psmithUI.url(forResource: slug, withExtension: "svg") else {
            return nil
        }
        guard let img = NSImage(contentsOf: url) else { return nil }
        img.isTemplate = !isColorVariant
        cache.setObject(img, forKey: key)
        return img

        #elseif canImport(UIKit)
        // iOS: UIImage can't decode raw SVG bytes from arbitrary file
        // URLs (asset catalogs only). The SwiftPM resource bundle has a
        // `<slug>.png` alongside each `<slug>.svg` (built by
        // `scripts/convert-svgs-to-pngs.sh`); load that via
        // contentsOfFile, which handles PNG natively.
        guard let url = Bundle.psmithUI.url(forResource: slug, withExtension: "png"),
              let img = UIImage(contentsOfFile: url.path) else {
            return nil
        }
        // Color variants render as authored; monochrome variants tint
        // to the inherited `foregroundStyle` via `.alwaysTemplate`.
        let rendered = img.withRenderingMode(isColorVariant ? .alwaysOriginal : .alwaysTemplate)
        cache.setObject(rendered, forKey: key)
        return rendered

        #else
        return nil
        #endif
    }
}

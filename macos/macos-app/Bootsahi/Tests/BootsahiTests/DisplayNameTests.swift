import XCTest
@testable import Bootsahi

/// The display rule (catalog/README.md "Display names" in the monorepo): one
/// title per system, the desktop first for TunaOS images, and the code name
/// only in small print.
final class DisplayNameTests: XCTestCase {

    /// Repository root, from this file's path: Tests/BootsahiTests/<file>.
    private var repoRoot: URL {
        var url = URL(fileURLWithPath: #filePath)
        for _ in 0..<5 { url.deleteLastPathComponent() }
        return url
    }

    private func bundledEntries() throws -> [CatalogEntry] {
        let url = repoRoot.appendingPathComponent("macos-app/Bootsahi/Sources/Bootsahi/Resources/catalog.json")
        return try JSONDecoder().decode(Catalog.self, from: Data(contentsOf: url)).entries
    }

    private func entry(imgref: String, name: String, desktopName: String?, base: String?,
                       distinguisher: String? = nil) -> CatalogEntry {
        CatalogEntry(variant: "bonito", desktop: "gnome", stream: "stable",
                     imgref: imgref, description: "fixture",
                     cosignIdentity: "identity", cosignIssuer: "issuer", verified: true,
                     name: name, desktopName: desktopName, base: base, distinguisher: distinguisher)
    }

    func testBundledTitlesAreUniqueAndLeaveOutTheCodeName() throws {
        let entries = try bundledEntries()
        XCTAssertEqual(Set(entries.map(\.title)).count, entries.count, "two entries share a title")
        for e in entries where e.isTunaOS {
            let codeName = try XCTUnwrap(e.name)
            XCTAssertFalse(e.title.contains(codeName), e.title)
            XCTAssertFalse(e.subtitle.contains(codeName), e.subtitle)
            XCTAssertTrue(e.codeNameDetail?.contains(codeName) ?? false)
        }
    }

    func testTunaOSTitleAddsTheShortBaseOnlyWhenTheCatalogGivesOne() {
        let shared = entry(imgref: "ghcr.io/tuna-os/bonito:gnome-asahi", name: "Bonito",
                           desktopName: "GNOME", base: "Fedora 44", distinguisher: "Fedora")
        XCTAssertEqual(shared.title, "Bluefin GNOME (Fedora base)")
        XCTAssertEqual(shared.subtitle, "Based on Fedora 44")
        let unique = entry(imgref: "ghcr.io/tuna-os/bonito:gnome-asahi", name: "Bonito",
                           desktopName: "GNOME", base: "Fedora 44")
        XCTAssertEqual(unique.title, "Bluefin GNOME")
    }

    func testOtherProductsKeepTheirName() {
        let bluefin = entry(imgref: "ghcr.io/projectbluefin/bluefin:stable", name: "Bluefin",
                            desktopName: "GNOME", base: "Universal Blue (Fedora)")
        XCTAssertEqual(bluefin.title, "Bluefin")
        XCTAssertEqual(bluefin.subtitle, "GNOME, based on Universal Blue (Fedora)")
        XCTAssertNil(bluefin.codeNameDetail)
    }
}

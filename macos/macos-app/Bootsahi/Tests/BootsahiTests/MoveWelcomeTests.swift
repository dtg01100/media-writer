import AppKit
import MacMoveCore
import SwiftUI
import XCTest
@testable import Bootsahi

/// The move flow's first screen: each code has words (never pinned here),
/// Drive mode is the only way in, and each generation renders. The renders go
/// to BOOTSAHI_MOVE_CAPTURE_DIR when it is set (the macos-move workflow).
@MainActor
final class MoveWelcomeTests: XCTestCase {

    // ── profiles, one for each generation ─────────────────────────────────

    static func profile(arch: String, model: String, brand: String, bridge: MacProfile.BridgeChip,
                        virtual: Bool = false, macOS: String = "15.1", fileVault: Bool = false,
                        snapshots: Int = 0, broadcom: Bool = false, fusion: Bool = false) -> MacProfile {
        let gb: Int64 = 1_000_000_000
        return MacProfile(
            hardware: .init(arch: arch, model: model, cpuBrand: brand, bridge: bridge, virtualMachine: virtual),
            os: .init(productVersion: macOS, fileVault: fileVault, sip: .enabled),
            disk: .init(filesystem: "apfs", fusion: fusion, internal: true, solidState: true,
                        containerReference: "disk1", physicalStores: ["disk0s2"],
                        containerSize: 500 * gb, containerFree: 250 * gb,
                        resizeLimits: .init(currentSize: 500 * gb, minimumSize: 150 * gb,
                                            preferredMinimumSize: 160 * gb, maximumSize: 500 * gb),
                        localSnapshots: snapshots),
            wifi: broadcom ? .init(cardType: "Wi-Fi (0x14E4, 0x7BF)", vendor: "broadcom") : nil)
    }

    static let generations: [(name: String, profile: MacProfile)] = [
        ("move-intel-no-t2", profile(arch: "x86_64", model: "MacBookPro14,1",
                                     brand: "Intel(R) Core(TM) i5-7360U CPU @ 2.30GHz", bridge: .none,
                                     macOS: "13.6.9", broadcom: true)),
        ("move-intel-t2", profile(arch: "x86_64", model: "MacBookPro16,1",
                                  brand: "Intel(R) Core(TM) i9-9880H CPU @ 2.30GHz", bridge: .t2,
                                  fileVault: true, snapshots: 2, broadcom: true)),
        ("move-apple-m1", profile(arch: "arm64", model: "MacBookAir10,1", brand: "Apple M1", bridge: .none,
                                  macOS: "14.6.1", fileVault: true)),
        ("move-apple-m3-refused", profile(arch: "arm64", model: "Mac15,3", brand: "Apple M3", bridge: .none)),
        ("move-virtual-drive-mode", profile(arch: "x86_64", model: "iMacPro1,1",
                                            brand: "Intel(R) Xeon(R) CPU @ 2.20GHz", bridge: .none,
                                            virtual: true, macOS: "15.0")),
    ]

    // ── words for each code ───────────────────────────────────────────────

    func testEachCodeHasWords() {
        for code in MoveRefusal.allCases {
            XCTAssertFalse(MoveCopy.refusal(code).isEmpty, code.rawValue)
        }
        for code in MoveNote.allCases {
            let step = MoveCopy.step(code)
            let note = MoveCopy.note(code)
            XCTAssertTrue((step == nil) != (note == nil), "\(code.rawValue) must be one step or one note")
            XCTAssertFalse((step ?? note ?? "").isEmpty, code.rawValue)
        }
        for (_, profile) in Self.generations {
            let eligibility = MoveEligibility.evaluate(profile, driveMode: true)
            XCTAssertFalse(MoveCopy.headline(eligibility).isEmpty)
            XCTAssertFalse(MoveCopy.generationName(eligibility.macClass).isEmpty)
        }
    }

    /// Each generation gets its own headline; a refused Mac gets the refusal one.
    func testHeadlinesDifferByGeneration() {
        var seen: [String: String] = [:]
        for (name, profile) in Self.generations where !name.hasSuffix("refused") && !name.contains("virtual") {
            let headline = MoveCopy.headline(MoveEligibility.evaluate(profile, driveMode: false))
            XCTAssertNil(seen[headline], "\(name) shares its headline with \(seen[headline] ?? "")")
            seen[headline] = name
        }
        let refused = MoveEligibility.evaluate(Self.generations[3].profile, driveMode: false)
        XCTAssertFalse(refused.isEligible)
        XCTAssertNil(seen[MoveCopy.headline(refused)])
    }

    // ── Drive mode is the only way in ─────────────────────────────────────

    func testLaunchNeedsDriveMode() throws {
        let file = FileManager.default.temporaryDirectory.appendingPathComponent("move-\(UUID().uuidString).json")
        defer { try? FileManager.default.removeItem(at: file) }
        try Self.generations[4].profile.jsonData().write(to: file)

        XCTAssertNil(MoveLaunch.current(environment: ["BOOTSAHI_MOVE_PROFILE": file.path]))
        XCTAssertNil(MoveLaunch.current(environment: ["BOOTSAHI_E2E_DRIVE": "1"]))
        let launched = try XCTUnwrap(MoveLaunch.current(
            environment: ["BOOTSAHI_E2E_DRIVE": "1", "BOOTSAHI_MOVE_PROFILE": file.path]))
        XCTAssertEqual(launched.0.hardware.model, "iMacPro1,1")
        // Drive mode accepts the VM, and says so.
        XCTAssertTrue(launched.1.isEligible)
        XCTAssertTrue(launched.1.notes.contains(.virtualDriveMode))
        XCTAssertNil(MoveLaunch.current(environment: ["BOOTSAHI_E2E_DRIVE": "1",
                                                      "BOOTSAHI_MOVE_PROFILE": "/nonexistent.json"]))
    }

    /// A profile path that cannot be read or decoded is reported, with the path.
    func testUnusableProfileIsReported() throws {
        let bad = FileManager.default.temporaryDirectory.appendingPathComponent("move-\(UUID().uuidString).json")
        defer { try? FileManager.default.removeItem(at: bad) }
        try Data("not json".utf8).write(to: bad)
        for path in ["/nonexistent.json", bad.path] {
            var lines: [String] = []
            XCTAssertNil(MoveLaunch.current(
                environment: ["BOOTSAHI_E2E_DRIVE": "1", "BOOTSAHI_MOVE_PROFILE": path],
                report: { lines.append($0) }))
            XCTAssertEqual(lines.count, 1)
            XCTAssertTrue(lines.first?.contains(path) == true)
        }
    }

    // ── each generation renders ───────────────────────────────────────────

    /// Opt-in, like ScreenshotCaptureTests: a plain `swift test` opens no window.
    func testEachGenerationRenders() throws {
        guard let dir = ProcessInfo.processInfo.environment["BOOTSAHI_MOVE_CAPTURE_DIR"] else {
            throw XCTSkip("BOOTSAHI_MOVE_CAPTURE_DIR not set — capture is opt-in")
        }
        NSApplication.shared.setActivationPolicy(.regular)
        let out: URL? = URL(fileURLWithPath: dir, isDirectory: true)
        if let out { try FileManager.default.createDirectory(at: out, withIntermediateDirectories: true) }
        for (name, profile) in Self.generations {
            let drive = name.contains("virtual")
            let view = MoveWelcomeView(profile: profile,
                                       eligibility: MoveEligibility.evaluate(profile, driveMode: drive))
            let image = try XCTUnwrap(Self.render(AnyView(view)), name)
            XCTAssertGreaterThan(Self.ink(image), 0.01, "\(name) rendered blank")
            if let out {
                let rep = NSBitmapImageRep(cgImage: image)
                let data = try XCTUnwrap(rep.representation(using: .png, properties: [:]))
                try data.write(to: out.appendingPathComponent("\(name).png"))
            }
        }
    }

    static func render(_ view: AnyView) -> CGImage? {
        let size = CGSize(width: 860, height: 640)
        let host = NSHostingView(rootView: AnyView(view
            .frame(width: size.width, height: size.height)
            .background(Color(nsColor: .windowBackgroundColor))))
        host.frame = NSRect(origin: .zero, size: size)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled, .closable],
                              backing: .buffered, defer: false)
        window.contentView = host
        window.makeKeyAndOrderFront(nil)
        host.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        guard let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { return nil }
        host.cacheDisplay(in: host.bounds, to: rep)
        window.orderOut(nil)
        return rep.cgImage
    }

    /// The share of pixels that differ from the top-left (background) pixel.
    static func ink(_ image: CGImage) -> Double {
        let rep = NSBitmapImageRep(cgImage: image)
        guard let background = rep.colorAt(x: 0, y: 0) else { return 0 }
        var differ = 0, total = 0
        for y in stride(from: 0, to: rep.pixelsHigh, by: 4) {
            for x in stride(from: 0, to: rep.pixelsWide, by: 4) {
                total += 1
                if let color = rep.colorAt(x: x, y: y), color != background { differ += 1 }
            }
        }
        return total == 0 ? 0 : Double(differ) / Double(total)
    }
}

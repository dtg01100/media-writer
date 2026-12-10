// swift-tools-version:5.9
// UNVERIFIED — written and reviewed with no Swift toolchain available
// (no macOS host in this session). See README.md before trusting anything
// here compiles. Run `swift build` and `swift test` on a real Mac first.
import PackageDescription

let package = Package(
    name: "Bootsahi",
    platforms: [
        .macOS(.v13) // matches asahi-installer's own MIN_MACOS_VERSION
    ],
    dependencies: [
        // "Move this Mac to Linux": the profile, the planner, the exporter.
        .package(path: "../MacMove"),
    ],
    targets: [
        // The "Write a USB installer" mode without UI: helper protocol
        // models, the JSON Lines parser, helper process launching (direct and
        // elevated), the write flow as a pure reducer and its side effects.
        // Apache-2.0, copied from the Bluefin Media Writer macOS app (see
        // LICENSE-APACHE-2.0); a library so it is unit-testable without
        // SwiftUI or the install flow.
        .target(
            name: "MediaWriterCore",
            path: "Sources/MediaWriterCore"
        ),
        .executableTarget(
            name: "Bootsahi",
            dependencies: ["MediaWriterCore", .product(name: "MacMoveCore", package: "MacMove")],
            path: "Sources/Bootsahi",
            resources: [
                .copy("Resources/catalog.json"),
                .copy("Resources/supported-models.json"),
            ]
        ),
        .testTarget(
            name: "BootsahiTests",
            dependencies: ["Bootsahi", "MediaWriterCore", .product(name: "MacMoveCore", package: "MacMove")],
            path: "Tests/BootsahiTests"
        ),
    ]
)

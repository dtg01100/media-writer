// swift-tools-version:5.9
import PackageDescription

// The "move this Mac to Linux" core: the Mac
// profile, the generation classifier, the space planner and the exporter.
// It uses Foundation only, so `swift test` runs on Linux too. The parts that
// read the live Mac (sysctl, diskutil, system_profiler) are behind
// `#if canImport(Darwin)`; only a run on a real Mac exercises them.
let package = Package(
    name: "MacMove",
    platforms: [
        .macOS(.v13) // the same floor as the Bootsahi app
    ],
    products: [
        .library(name: "MacMoveCore", targets: ["MacMoveCore"]),
        .executable(name: "tunaos-mac-move", targets: ["tunaos-mac-move"]),
    ],
    targets: [
        .target(name: "MacMoveCore", path: "Sources/MacMoveCore"),
        .executableTarget(
            name: "tunaos-mac-move",
            dependencies: ["MacMoveCore"],
            path: "Sources/tunaos-mac-move"
        ),
        .testTarget(
            name: "MacMoveCoreTests",
            dependencies: ["MacMoveCore"],
            path: "Tests/MacMoveCoreTests",
            resources: [.copy("Fixtures")]
        ),
    ]
)

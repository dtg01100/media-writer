import XCTest
@testable import Bootsahi

/// D5: the startup-disk step on an Intel Mac. A fake runner stands in for
/// bless and systemsetup, so no test touches this machine's startup disk.
final class StartupDiskTests: XCTestCase {
    private let target = StartupDisk.Target(bsdName: "disk0s3", mountPoint: "/Volumes/TUNAESP")

    /// A runner that answers `bless --getBoot` from a queue and records every
    /// call. Each set command exits with the status the test gives.
    private final class FakeTools {
        var calls: [[String]] = []
        var getBootAnswers: [String]
        var blessSetStatus: Int32 = 0
        var systemsetupStatus: Int32 = 0

        init(getBootAnswers: [String]) { self.getBootAnswers = getBootAnswers }

        func run(_ tool: String, _ arguments: [String]) -> StartupDisk.CommandResult {
            calls.append([tool] + arguments)
            if tool == StartupDisk.blessPath && arguments == ["--getBoot"] {
                let answer = getBootAnswers.isEmpty ? "" : getBootAnswers.removeFirst()
                return .init(status: 0, stdout: answer + "\n", stderr: "")
            }
            if tool == StartupDisk.blessPath {
                return .init(status: blessSetStatus, stdout: "", stderr: blessSetStatus == 0 ? "" : "bless failed")
            }
            return .init(status: systemsetupStatus, stdout: "", stderr: "")
        }
    }

    func testBlessThatGetBootConfirmsIsEnough() {
        let tools = FakeTools(getBootAnswers: ["/dev/disk0s3"])
        let outcome = StartupDisk(runner: tools.run).makeDefault(target)

        XCTAssertEqual(outcome.verifiedBy, .bless)
        XCTAssertFalse(outcome.needsWalkthrough)
        XCTAssertEqual(outcome.attempts.count, 1)
        XCTAssertEqual(tools.calls.first, [
            StartupDisk.blessPath, "--mount", "/Volumes/TUNAESP",
            "--file", "/Volumes/TUNAESP/EFI/BOOT/BOOTX64.EFI", "--setBoot",
        ])
        XCTAssertFalse(tools.calls.contains { $0.first == StartupDisk.systemsetupPath })
    }

    func testBlessExitZeroIsNotProof() {
        // bless says yes, but the startup disk is still the macOS volume.
        let tools = FakeTools(getBootAnswers: ["/dev/disk1s1", "/dev/disk0s3"])
        let outcome = StartupDisk(runner: tools.run).makeDefault(target)

        XCTAssertEqual(outcome.verifiedBy, .systemsetup)
        XCTAssertEqual(outcome.attempts.map(\.method), [.bless, .systemsetup])
        XCTAssertEqual(outcome.attempts.first?.bootDevice, "/dev/disk1s1")
        XCTAssertTrue(tools.calls.contains([StartupDisk.systemsetupPath, "-setstartupdisk", "/Volumes/TUNAESP"]))
    }

    func testBothToolsFailingAsksForTheWalkthrough() {
        let tools = FakeTools(getBootAnswers: ["/dev/disk1s1", "/dev/disk1s1"])
        tools.blessSetStatus = 3
        tools.systemsetupStatus = 1
        let outcome = StartupDisk(runner: tools.run).makeDefault(target)

        XCTAssertNil(outcome.verifiedBy)
        XCTAssertTrue(outcome.needsWalkthrough)
        XCTAssertEqual(outcome.attempts.count, 2)
        XCTAssertEqual(outcome.attempts.first?.set.status, 3)
    }

    func testAnotherPartitionOnTheSameDiskIsNotTunaESP() {
        // disk0s1 is Apple's own ESP: same disk, wrong partition.
        let tools = FakeTools(getBootAnswers: ["/dev/disk0s1", "/dev/disk0s31"])
        let outcome = StartupDisk(runner: tools.run).makeDefault(target)
        XCTAssertTrue(outcome.needsWalkthrough)
    }

    func testParseGetBoot() {
        XCTAssertEqual(StartupDisk.parseGetBoot("/dev/disk0s3\n"), "/dev/disk0s3")
        XCTAssertEqual(StartupDisk.parseGetBoot("\n  /dev/disk2s1  \n"), "/dev/disk2s1")
        XCTAssertNil(StartupDisk.parseGetBoot(""))
        XCTAssertNil(StartupDisk.parseGetBoot("Could not determine the boot device"))
        XCTAssertNil(StartupDisk.parseGetBoot("/dev/disk0s3; rm -rf /"))
    }

    func testCommandIsInertWithoutItsFlag() {
        XCTAssertNil(StartupDiskCommand.runIfRequested(["Bootsahi", "--target", "x"]))
    }

    func testCommandRefusesBadArguments() {
        var lines: [String] = []
        let tools = FakeTools(getBootAnswers: [])
        XCTAssertEqual(StartupDiskCommand.runIfRequested(
            ["Bootsahi", "--make-startup-disk", "disk0s3"], runner: tools.run, print: { lines.append($0) }), 2)
        XCTAssertEqual(StartupDiskCommand.runIfRequested(
            ["Bootsahi", "--make-startup-disk", "../disk0s3", "/Volumes/TUNAESP"],
            runner: tools.run, print: { lines.append($0) }), 2)
        XCTAssertTrue(tools.calls.isEmpty, "a bad argument must not run bless")
    }

    func testCommandPrintsTheOutcomeAndItsStatus() throws {
        var lines: [String] = []
        let ok = FakeTools(getBootAnswers: ["/dev/disk0s3"])
        XCTAssertEqual(StartupDiskCommand.runIfRequested(
            ["Bootsahi", "--make-startup-disk", "disk0s3", "/Volumes/TUNAESP"],
            runner: ok.run, print: { lines.append($0) }), 0)
        let decoded = try JSONDecoder().decode(StartupDisk.Outcome.self, from: Data(lines.last!.utf8))
        XCTAssertEqual(decoded.verifiedBy, .bless)

        let refused = FakeTools(getBootAnswers: ["/dev/disk1s1", "/dev/disk1s1"])
        XCTAssertEqual(StartupDiskCommand.runIfRequested(
            ["Bootsahi", "--make-startup-disk", "disk0s3", "/Volumes/TUNAESP"],
            runner: refused.run, print: { lines.append($0) }), 3)
    }
}

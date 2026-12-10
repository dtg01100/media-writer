import XCTest
@testable import MacMoveCore

/// The guards of the one command that changes the disk. The real resize runs
/// in the disk-image rehearsal (scripts/mac-move-rehearsal.sh).
final class ContainerShrinkerTests: XCTestCase {
    let gb = SpacePlanner.gigabyte

    final class RecordingRunner: CommandRunning {
        var calls: [[String]] = []
        var outputs: [String: CommandResult] = [:]
        func run(_ arguments: [String]) -> CommandResult {
            calls.append(arguments)
            return outputs[arguments.joined(separator: " ")] ?? CommandResult(status: 0, output: Data())
        }
    }

    /// A 100 GB disk image (disk4) with 3 GB used, in Drive mode.
    private func imageProfile() throws -> MacProfile {
        var profile = try Fixtures.profile("virtual-dockur-imacpro1-1")
        profile.disk.containerReference = "disk5"
        profile.disk.physicalStores = ["disk4s2"]
        profile.disk.containerFree = 97 * gb
        profile.disk.resizeLimits = MacProfile.ResizeLimits(currentSize: 100 * gb, minimumSize: 4 * gb,
                                                            preferredMinimumSize: 5 * gb, maximumSize: 100 * gb)
        return profile
    }

    private func imagePlan(_ profile: MacProfile) throws -> SpacePlan {
        guard case .plan(let plan) = SpacePlanner.plan(profile, PlanRequest(exportBytes: 2 * gb), driveMode: true) else {
            throw XCTSkip("no plan")
        }
        return plan
    }

    func testRunsTheResizeAndChecksThePartitions() throws {
        let profile = try imageProfile()
        let plan = try imagePlan(profile)
        let runner = RecordingRunner()
        runner.outputs["/usr/sbin/diskutil list -plist disk4"] =
            CommandResult(status: 0, output: try Fixtures.data("probes/diskutil-list-after.plist"))
        let report = ContainerShrinker(runner: runner).shrink(plan: plan, profile: profile,
                                                             wholeDisk: "disk4", volume: "/Volumes/MOVEREHEARSAL")
        XCTAssertEqual(report.outcome, .done, report.reason ?? "")
        XCTAssertEqual(runner.calls.first, plan.resizeCommand)
        XCTAssertEqual(report.partitionsAfter.compactMap(\.name), ["EFI", "TUNAESP", "TUNABOX"])
        XCTAssertNil(report.thinExit)
    }

    func testRefusesAContainerOnAnotherDisk() throws {
        var profile = try imageProfile()
        profile.disk.physicalStores = ["disk0s2"] // the boot disk
        let plan = try imagePlan(profile)
        let runner = RecordingRunner()
        let report = ContainerShrinker(runner: runner).shrink(plan: plan, profile: profile,
                                                             wholeDisk: "disk4", volume: "/")
        XCTAssertEqual(report.outcome, .refused)
        XCTAssertEqual(runner.calls, [], "a refused shrink must run nothing")
    }

    func testRefusesWithNoCommand() throws {
        let profile = try Fixtures.profile("apple-m1-macbookair10-1")
        guard case .plan(let plan) = SpacePlanner.plan(profile, PlanRequest(exportBytes: gb), driveMode: false) else {
            return XCTFail("no plan")
        }
        let runner = RecordingRunner()
        let report = ContainerShrinker(runner: runner).shrink(plan: plan, profile: profile, wholeDisk: "disk0", volume: "/")
        XCTAssertEqual(report.outcome, .refused)
        XCTAssertEqual(runner.calls, [])
    }

    func testFailedResizeAndMissingPartitions() throws {
        let profile = try imageProfile()
        let plan = try imagePlan(profile)
        let runner = RecordingRunner()
        runner.outputs[plan.resizeCommand!.joined(separator: " ")] = CommandResult(status: 1, output: Data())
        XCTAssertEqual(ContainerShrinker(runner: runner).shrink(plan: plan, profile: profile, wholeDisk: "disk4",
                                                                volume: "/").outcome, .failed)
        // Exit 0, but diskutil list shows no box.
        let silent = RecordingRunner()
        XCTAssertEqual(ContainerShrinker(runner: silent).shrink(plan: plan, profile: profile, wholeDisk: "disk4",
                                                                volume: "/").outcome, .failed)
    }

    func testThinsSnapshotsFirstWhenThePlanSaysSo() throws {
        var profile = try imageProfile()
        profile.disk.localSnapshots = 3
        let plan = try imagePlan(profile)
        XCTAssertTrue(plan.thinSnapshotsFirst)
        let runner = RecordingRunner()
        _ = ContainerShrinker(runner: runner).shrink(plan: plan, profile: profile, wholeDisk: "disk4", volume: "/Volumes/X")
        XCTAssertEqual(runner.calls.first, ContainerShrinker.thinCommand(volume: "/Volumes/X", bytes: plan.linuxSpaceBytes))
        XCTAssertEqual(runner.calls.dropFirst().first, plan.resizeCommand)
    }

    func testPartitionNames() {
        XCTAssertTrue(ContainerShrinker.isPartition("disk4s2", of: "disk4"))
        XCTAssertFalse(ContainerShrinker.isPartition("disk40s2", of: "disk4"))
        XCTAssertFalse(ContainerShrinker.isPartition("disk4", of: "disk4"))
        XCTAssertFalse(ContainerShrinker.isPartition("disk0s2", of: "disk4"))
    }
}

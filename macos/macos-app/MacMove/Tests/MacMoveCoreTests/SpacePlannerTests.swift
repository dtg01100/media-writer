import XCTest
@testable import MacMoveCore

/// The space planner over the fixture profiles: copy-in by default,
/// bridge only when the space is too small, the 38 GB macOS floor, and a
/// refusal with the shortfall when even bridge mode does not fit.
final class SpacePlannerTests: XCTestCase {
    let gb = SpacePlanner.gigabyte

    private func plan(_ name: String, export: Int64, linux: Int64? = nil, drive: Bool = false) throws -> PlanResult {
        SpacePlanner.plan(try Fixtures.profile(name), PlanRequest(exportBytes: export, linuxSpaceBytes: linux),
                          driveMode: drive)
    }

    private func expectPlan(_ result: PlanResult, file: StaticString = #filePath, line: UInt = #line) throws -> SpacePlan {
        guard case .plan(let plan) = result else {
            XCTFail("expected a plan, got \(result)", file: file, line: line)
            throw XCTSkip("no plan")
        }
        return plan
    }

    /// Invariants that hold for every plan the planner makes.
    private func checkInvariants(_ plan: SpacePlan, _ profile: MacProfile, export: Int64, _ context: String) {
        let limits = profile.disk.resizeLimits!
        XCTAssertGreaterThanOrEqual(plan.newContainerBytes, limits.preferredMinimumSize ?? limits.minimumSize, context)
        XCTAssertEqual(plan.newContainerBytes + plan.linuxSpaceBytes, limits.currentSize, context)
        XCTAssertGreaterThanOrEqual(plan.macOSFreeAfterBytes, SpacePlanner.macOSFreeFloor, context)
        let root = plan.partitions.first { $0.role == .root }!.bytes
        let box = plan.partitions.first { $0.role == .box }!.bytes
        XCTAssertGreaterThanOrEqual(root, SpacePlanner.linuxRootMinimum, context)
        XCTAssertGreaterThanOrEqual(box, export, context)
        // Copy-in exactly when the root holds the OS and the export.
        XCTAssertEqual(plan.mode == .copyIn, root >= SpacePlanner.linuxRootMinimum + export, context)
        switch plan.generation {
        case .appleSilicon:
            XCTAssertNil(plan.resizeCommand, context)
            XCTAssertEqual(plan.partitions.map(\.role), [.stub, .esp, .root, .box], context)
        default:
            XCTAssertEqual(plan.partitions.map(\.role), [.esp, .box, .root], context)
            let command = plan.resizeCommand ?? []
            XCTAssertEqual(Array(command.prefix(4)), ["/usr/sbin/diskutil", "apfs", "resizeContainer",
                                                      profile.disk.containerReference!], context)
            XCTAssertTrue(command.contains("TUNAESP") && command.contains("TUNABOX"), context)
            // The Linux root is a placeholder partition with a PARTUUID,
            // last, with the rest of the space.
            XCTAssertEqual(Array(command.suffix(3)), ["MS-DOS FAT32", "TUNAROOT", "0"], context)
            XCTAssertFalse(command.contains("limits"), context)
        }
    }

    func testEveryFixtureAndExportSize() throws {
        for name in try Fixtures.profileNames() {
            let profile = try Fixtures.profile(name)
            for export in [Int64(0), 5 * gb, 20 * gb, 40 * gb, 60 * gb, 200 * gb] {
                for drive in [false, true] {
                    let context = "\(name) export=\(export / gb)GB drive=\(drive)"
                    let result = SpacePlanner.plan(profile, PlanRequest(exportBytes: export), driveMode: drive)
                    let eligibility = MoveEligibility.evaluate(profile, driveMode: drive)
                    switch result {
                    case .plan(let plan):
                        XCTAssertTrue(eligibility.isEligible, context)
                        checkInvariants(plan, profile, export: export, context)
                    case .refused(.notEligible(let codes)):
                        XCTAssertEqual(codes, eligibility.refusals, context)
                        XCTAssertFalse(eligibility.isEligible, context)
                    case .refused(.tooSmall(let short, _)):
                        XCTAssertTrue(eligibility.isEligible, context)
                        XCTAssertGreaterThan(short, 0, context)
                    case .refused(let other):
                        XCTFail("\(context): unexpected \(other)")
                    }
                }
            }
        }
    }

    // MacBookPro14,1: 250 GB container, 120 GB free, diskutil floor 115 GB.
    // macOS uses 130 GB and keeps 38 GB, so 82 GB can go to Linux.

    func testCopyInIsTheDefault() throws {
        let plan = try expectPlan(plan("intel-no-t2-macbookpro14-1", export: 20 * gb))
        XCTAssertEqual(plan.mode, .copyIn)
        XCTAssertEqual(plan.generation, .intelNoT2)
        XCTAssertFalse(plan.thinSnapshotsFirst)
    }

    func testBridgeOnlyWhenCopyInDoesNotFit() throws {
        let plan = try expectPlan(plan("intel-no-t2-macbookpro14-1", export: 40 * gb))
        XCTAssertEqual(plan.mode, .bridge)
        // All of the available space goes to Linux, and macOS keeps its floor.
        XCTAssertEqual(plan.macOSFreeAfterBytes, SpacePlanner.macOSFreeFloor)
    }

    func testTooSmallGivesTheShortfall() throws {
        let result = try plan("intel-no-t2-macbookpro14-1", export: 60 * gb)
        guard case .refused(.tooSmall(let short, let snapshots)) = result else {
            return XCTFail("expected tooSmall, got \(result)")
        }
        let box = SpacePlanner.boxBytes(forExport: 60 * gb)
        let need = SpacePlanner.intelESPBytes + box + SpacePlanner.linuxRootMinimum
        XCTAssertEqual(short, need - 82 * gb)
        XCTAssertFalse(snapshots)
    }

    func testSnapshotsAskForTheThinStep() throws {
        let plan = try expectPlan(plan("intel-t2-macbookpro16-1", export: 10 * gb))
        XCTAssertTrue(plan.thinSnapshotsFirst)
        let refused = try self.plan("intel-t2-macbookpro16-1", export: 300 * gb)
        guard case .refused(.tooSmall(_, let snapshots)) = refused else { return XCTFail("\(refused)") }
        XCTAssertTrue(snapshots)
    }

    func testSliderInsideAndOutsideTheRange() throws {
        let inside = try expectPlan(plan("intel-no-t2-macbookpro14-1", export: 5 * gb, linux: 60 * gb))
        XCTAssertEqual(inside.linuxSpaceBytes, 60 * gb)
        XCTAssertEqual(inside.mode, .copyIn)

        let tooMuch = try plan("intel-no-t2-macbookpro14-1", export: 5 * gb, linux: 100 * gb)
        guard case .refused(.requestOutOfRange(let low, let high)) = tooMuch else { return XCTFail("\(tooMuch)") }
        XCTAssertEqual(high, 82 * gb)
        XCTAssertLessThan(low, high)

        let tooLittle = try plan("intel-no-t2-macbookpro14-1", export: 5 * gb, linux: 10 * gb)
        guard case .refused(.requestOutOfRange) = tooLittle else { return XCTFail("\(tooLittle)") }
    }

    func testAppleSiliconLeavesThePartitionsToTheBackend() throws {
        let plan = try expectPlan(plan("apple-m1-macbookair10-1", export: 10 * gb))
        XCTAssertEqual(plan.generation, .appleSilicon)
        XCTAssertNil(plan.resizeCommand)
        // The disk-image rehearsal plans the Intel layout on Apple silicon too.
        let rehearsal = SpacePlanner.plan(try Fixtures.profile("apple-m1-macbookair10-1"),
                                          PlanRequest(exportBytes: 10 * gb), driveMode: false, imageRehearsal: true)
        guard case .plan(let image) = rehearsal else { return XCTFail("\(rehearsal)") }
        XCTAssertEqual(image.partitions.map(\.role), [.esp, .box, .root])
        XCTAssertNotNil(image.resizeCommand)
    }

    func testRefusedMacsGetNoPlan() throws {
        for name in ["apple-m3-mac15-3", "apple-m4-mac16-1", "intel-imac19-1-fusion", "intel-bridge-probe-failed"] {
            guard case .refused(.notEligible) = try plan(name, export: gb) else { return XCTFail(name) }
        }
        // A VM plans only in Drive mode.
        guard case .refused(.notEligible([.virtualMac])) = try plan("virtual-dockur-imacpro1-1", export: gb) else {
            return XCTFail("the VM must be refused outside Drive mode")
        }
        // In Drive mode the VM passes the gate. The default dockur disk
        // (64 GB) is too small for the macOS floor and a Linux root, so the
        // VM E2E needs a larger DISK_SIZE.
        guard case .refused(.tooSmall) = try plan("virtual-dockur-imacpro1-1", export: gb, drive: true) else {
            return XCTFail("a 64 GB VM disk cannot hold the macOS floor and a Linux root")
        }
        var large = try Fixtures.profile("virtual-dockur-imacpro1-1")
        large.disk.resizeLimits = MacProfile.ResizeLimits(currentSize: 128 * gb, minimumSize: 20 * gb,
                                                          preferredMinimumSize: 22 * gb, maximumSize: 128 * gb)
        large.disk.containerFree = 104 * gb
        guard case .plan = SpacePlanner.plan(large, PlanRequest(exportBytes: gb), driveMode: true) else {
            return XCTFail("a 128 GB VM disk must plan in Drive mode")
        }
    }

    func testNoLimitsNoPlan() throws {
        var profile = try Fixtures.profile("intel-no-t2-macbookpro14-1")
        profile.disk.resizeLimits = nil
        XCTAssertEqual(SpacePlanner.plan(profile, PlanRequest(exportBytes: gb), driveMode: false),
                       .refused(.noResizeLimits))
    }

    func testIntelResizeCommandShape() {
        let command = SpacePlanner.intelResizeCommand(
            container: "disk1", newContainerBytes: 100 * gb,
            partitions: [PlannedPartition(role: .esp, name: "TUNAESP", bytes: 600_000_000),
                         PlannedPartition(role: .box, name: "TUNABOX", bytes: 5 * gb),
                         PlannedPartition(role: .root, name: "TUNAROOT", bytes: 40 * gb)])
        XCTAssertEqual(command, ["/usr/sbin/diskutil", "apfs", "resizeContainer", "disk1", "100000000000B",
                                 "MS-DOS FAT32", "TUNAESP", "600000000B",
                                 "ExFAT", "TUNABOX", "5000000000B",
                                 "MS-DOS FAT32", "TUNAROOT", "0"])
    }
}

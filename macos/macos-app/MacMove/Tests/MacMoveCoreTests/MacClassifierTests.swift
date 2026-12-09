import XCTest
@testable import MacMoveCore

/// The generation classifier and the eligibility gate over one fixture
/// profile for each generation. The expectations are codes, never sentences.
final class MacClassifierTests: XCTestCase {

    struct Expectation {
        var generation: MacGeneration
        var chip: AppleChip?
        var virtual: Bool?
        /// Refusals outside Drive mode.
        var refusals: Set<MoveRefusal>
        /// Refusals in Drive mode.
        var driveRefusals: Set<MoveRefusal>
        var notes: Set<MoveNote> = []
    }

    static let expectations: [String: Expectation] = [
        "intel-no-t2-macbookpro14-1": Expectation(
            generation: .intelNoT2, virtual: false, refusals: [], driveRefusals: [],
            notes: [.intelDefaultBoot, .broadcomWifi]),
        // A T1 does not guard boot: the "no T2" class.
        "intel-t1-macbookpro13-2": Expectation(
            generation: .intelNoT2, virtual: false, refusals: [], driveRefusals: [],
            notes: [.intelDefaultBoot, .broadcomWifi]),
        "intel-t2-macbookpro16-1": Expectation(
            generation: .intelT2, virtual: false, refusals: [], driveRefusals: [],
            notes: [.t2SecurityStep, .intelDefaultBoot, .fileVaultOn, .localSnapshots, .broadcomWifi]),
        // A 2019 iMac with no T2, and a Fusion Drive.
        "intel-imac19-1-fusion": Expectation(
            generation: .intelNoT2, virtual: false, refusals: [.fusionDrive], driveRefusals: [.fusionDrive],
            notes: [.intelDefaultBoot]),
        // The bridge probe failed: never guess from hw.model.
        "intel-bridge-probe-failed": Expectation(
            generation: .unknown, virtual: false, refusals: [.generationUnknown],
            driveRefusals: [.generationUnknown]),
        "apple-m1-macbookair10-1": Expectation(
            generation: .appleSilicon, chip: .m1, virtual: false, refusals: [], driveRefusals: [],
            notes: [.recoveryApproval, .fileVaultOn]),
        "apple-m1-macos-12": Expectation(
            generation: .appleSilicon, chip: .m1, virtual: false, refusals: [.macOSTooOld],
            driveRefusals: [.macOSTooOld], notes: [.recoveryApproval]),
        "apple-m2-pro-mac14-9": Expectation(
            generation: .appleSilicon, chip: .m2, virtual: false, refusals: [], driveRefusals: [],
            notes: [.recoveryApproval, .localSnapshots]),
        "apple-m3-mac15-3": Expectation(
            generation: .appleSilicon, chip: .m3, virtual: false, refusals: [.chipNotYet],
            driveRefusals: [.chipNotYet], notes: [.recoveryApproval]),
        "apple-m4-mac16-1": Expectation(
            generation: .appleSilicon, chip: .m4OrLater, virtual: false, refusals: [.chipUnsupported],
            driveRefusals: [.chipUnsupported], notes: [.recoveryApproval]),
        // dockur/macos: a T2 model name, no T2 chip, a VM.
        "virtual-dockur-imacpro1-1": Expectation(
            generation: .intelNoT2, virtual: true, refusals: [.virtualMac], driveRefusals: [],
            notes: [.intelDefaultBoot]),
        // Recorded on the hosted runners (macos-move.yml, job "profile").
        "hosted-macos-15-arm64": Expectation(
            generation: .appleSilicon, chip: .m1, virtual: true, refusals: [.virtualMac], driveRefusals: [],
            notes: [.recoveryApproval]),
        "hosted-macos-15-intel": Expectation(
            generation: .intelNoT2, virtual: true, refusals: [.virtualMac], driveRefusals: [],
            notes: [.intelDefaultBoot]),
        "virtual-hosted-arm64": Expectation(
            generation: .appleSilicon, chip: .m1, virtual: true, refusals: [.virtualMac], driveRefusals: [],
            notes: [.recoveryApproval]),
    ]

    func testEveryFixtureHasAnExpectation() throws {
        XCTAssertEqual(Set(try Fixtures.profileNames()), Set(Self.expectations.keys))
    }

    func testEachGeneration() throws {
        for (name, want) in Self.expectations {
            let profile = try Fixtures.profile(name)
            let macClass = MacClassifier.classify(profile)
            XCTAssertEqual(macClass.generation, want.generation, name)
            XCTAssertEqual(macClass.chip, want.chip, name)
            XCTAssertEqual(macClass.virtual, want.virtual, name)

            let normal = MoveEligibility.evaluate(profile, driveMode: false)
            XCTAssertEqual(Set(normal.refusals), want.refusals, "\(name) refusals")
            XCTAssertEqual(normal.isEligible, want.refusals.isEmpty, name)
            XCTAssertEqual(Set(normal.notes), want.notes, "\(name) notes")

            let drive = MoveEligibility.evaluate(profile, driveMode: true)
            XCTAssertEqual(Set(drive.refusals), want.driveRefusals, "\(name) drive refusals")
            if want.virtual == true {
                XCTAssertTrue(drive.notes.contains(.virtualDriveMode), name)
            }
        }
    }

    /// The trap: the model name of a T2 Mac with no T2 chip.
    func testModelNameAloneNeverMakesAT2() throws {
        var profile = try Fixtures.profile("virtual-dockur-imacpro1-1")
        XCTAssertEqual(profile.hardware.model, "iMacPro1,1")
        XCTAssertEqual(MacClassifier.classify(profile).generation, .intelNoT2)
        profile.hardware.bridge = .t2
        XCTAssertEqual(MacClassifier.classify(profile).generation, .intelT2)
    }

    /// A VM is refused outside Drive mode, also when the rest is fine.
    func testVirtualMacNeedsDriveMode() throws {
        let profile = try Fixtures.profile("virtual-dockur-imacpro1-1")
        XCTAssertFalse(MoveEligibility.evaluate(profile, driveMode: false).isEligible)
        XCTAssertTrue(MoveEligibility.evaluate(profile, driveMode: true).isEligible)
    }

    func testUnreadableVirtualProbeFailsClosed() throws {
        var profile = try Fixtures.profile("apple-m1-macbookair10-1")
        profile.hardware.virtualMachine = nil
        for drive in [false, true] {
            XCTAssertTrue(MoveEligibility.evaluate(profile, driveMode: drive).refusals.contains(.virtualUnknown))
        }
    }

    func testDiskRefusals() throws {
        var profile = try Fixtures.profile("intel-no-t2-macbookpro14-1")
        profile.disk.filesystem = "hfs"
        XCTAssertEqual(MoveEligibility.evaluate(profile, driveMode: false).refusals, [.bootDiskNotAPFS])
        profile.disk.filesystem = nil
        XCTAssertEqual(MoveEligibility.evaluate(profile, driveMode: false).refusals, [.bootDiskUnknown])
        profile.disk.filesystem = "apfs"
        profile.disk.containerReference = nil
        XCTAssertEqual(MoveEligibility.evaluate(profile, driveMode: false).refusals, [.bootDiskUnknown])
        profile.disk.containerReference = "disk1"
        profile.disk.internal = false
        XCTAssertEqual(MoveEligibility.evaluate(profile, driveMode: false).refusals, [.externalBootDisk])
        // Only the disk-image rehearsal accepts an external container.
        XCTAssertEqual(MoveEligibility.evaluate(profile, driveMode: false, imageRehearsal: true).refusals, [])
    }

    func testChipFromBrand() {
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M1"), .m1)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M1 (Virtual)"), .m1)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M2 Ultra"), .m2)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M3 Max"), .m3)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M4 Pro"), .m4OrLater)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Apple M10"), .m4OrLater)
        XCTAssertEqual(MacClassifier.chip(fromBrand: "Intel(R) Core(TM) M3-6Y30"), .unknown)
        XCTAssertEqual(MacClassifier.chip(fromBrand: nil), .unknown)
        XCTAssertEqual(MacClassifier.chip(fromBrand: ""), .unknown)
    }

    func testVersionCompare() {
        XCTAssertTrue(MoveEligibility.versionAtLeast("13.5", [13, 5]))
        XCTAssertTrue(MoveEligibility.versionAtLeast("13.5.1", [13, 5]))
        XCTAssertTrue(MoveEligibility.versionAtLeast("14", [13, 5]))
        XCTAssertFalse(MoveEligibility.versionAtLeast("13.4.1", [13, 5]))
        XCTAssertFalse(MoveEligibility.versionAtLeast("12.7", [13, 5]))
        XCTAssertFalse(MoveEligibility.versionAtLeast("", [13, 5]))
        XCTAssertFalse(MoveEligibility.versionAtLeast("15.beta", [13, 5]))
    }

    func testProfileRoundTrips() throws {
        for name in try Fixtures.profileNames() {
            let profile = try Fixtures.profile(name)
            XCTAssertEqual(try MacProfile.decode(profile.jsonData()), profile, name)
        }
    }
}

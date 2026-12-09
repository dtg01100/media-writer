import XCTest
@testable import MacMoveCore

/// The probe parsers over recorded output, and the collector over a fake
/// system. The live probe test runs only on a Mac with MACMOVE_LIVE_EXPECT set.
final class MacProfileCollectorTests: XCTestCase {

    // ── parsers ───────────────────────────────────────────────────────────

    func testBridgeParser() throws {
        let t2 = try ProbeParsers.bridge(systemProfilerJSON: Fixtures.data("probes/bridge-t2.json"))
        XCTAssertEqual(t2.0, .t2)
        XCTAssertNotNil(t2.1)
        XCTAssertEqual(try ProbeParsers.bridge(systemProfilerJSON: Fixtures.data("probes/bridge-t1.json")).0, .t1)
        XCTAssertEqual(try ProbeParsers.bridge(systemProfilerJSON: Fixtures.data("probes/bridge-none.json")).0, .none)
        XCTAssertThrowsError(try ProbeParsers.bridge(systemProfilerJSON: Data("not json".utf8)))
        XCTAssertThrowsError(try ProbeParsers.bridge(systemProfilerJSON: Data("{}".utf8)))
    }

    func testBridgeNameWithAnUnknownChip() throws {
        let json = #"{"SPiBridgeDataType":[{"ibridge_model_name":"Apple Future Chip"}]}"#
        XCTAssertEqual(try ProbeParsers.bridge(systemProfilerJSON: Data(json.utf8)).0, .other)
    }

    func testWifiParser() throws {
        let wifi = try XCTUnwrap(ProbeParsers.wifi(systemProfilerJSON: Fixtures.data("probes/airport-broadcom.json")))
        XCTAssertEqual(wifi.vendor, "broadcom")
        XCTAssertEqual(wifi.interface, "en0")
        XCTAssertNil(try ProbeParsers.wifi(systemProfilerJSON: Fixtures.data("probes/airport-none.json")))
    }

    func testDiskInfoParser() throws {
        let disk = try ProbeParsers.diskInfo(plist: Fixtures.data("probes/diskinfo-apfs.plist"))
        XCTAssertEqual(disk.filesystem, "apfs")
        XCTAssertEqual(disk.containerReference, "disk3")
        XCTAssertEqual(disk.physicalStores, ["disk0s2"])
        XCTAssertEqual(disk.fusion, false)
        XCTAssertEqual(disk.internal, true)
        XCTAssertEqual(disk.containerFree, 120_000_000_000)
        XCTAssertThrowsError(try ProbeParsers.diskInfo(plist: Data("garbage".utf8)))
    }

    func testResizeLimitsParser() throws {
        let limits = try ProbeParsers.resizeLimits(plist: Fixtures.data("probes/limits.plist"))
        XCTAssertEqual(limits.currentSize, 494_384_795_648)
        XCTAssertEqual(limits.minimumSize, 180_000_000_000)
        XCTAssertEqual(limits.preferredMinimumSize, 190_000_000_000)
        XCTAssertThrowsError(try ProbeParsers.resizeLimits(plist: Fixtures.data("probes/diskinfo-apfs.plist")))
    }

    func testTextParsers() throws {
        XCTAssertEqual(ProbeParsers.fileVault(fdesetupStatus: try Fixtures.text("probes/fdesetup-on.txt")), true)
        XCTAssertEqual(ProbeParsers.fileVault(fdesetupStatus: try Fixtures.text("probes/fdesetup-off.txt")), false)
        XCTAssertNil(ProbeParsers.fileVault(fdesetupStatus: ""))
        XCTAssertEqual(ProbeParsers.sip(csrutilStatus: try Fixtures.text("probes/csrutil-enabled.txt")), .enabled)
        XCTAssertEqual(ProbeParsers.sip(csrutilStatus: try Fixtures.text("probes/csrutil-disabled.txt")), .disabled)
        XCTAssertEqual(ProbeParsers.sip(csrutilStatus: "nonsense"), .unknown)
        XCTAssertEqual(ProbeParsers.localSnapshotCount(tmutilList: try Fixtures.text("probes/tmutil-two.txt")), 2)
        XCTAssertEqual(ProbeParsers.localSnapshotCount(tmutilList: try Fixtures.text("probes/tmutil-none.txt")), 0)
    }

    // ── the collector over a fake system ──────────────────────────────────

    struct FakeRunner: CommandRunning {
        var outputs: [String: CommandResult]
        func run(_ arguments: [String]) -> CommandResult {
            outputs[arguments.joined(separator: " ")] ?? CommandResult(status: 127, output: Data())
        }
    }

    struct FakeSysctl: SysctlReading {
        var ints: [String: Int]
        var strings: [String: String]
        func int(_ name: String) -> Int? { ints[name] }
        func string(_ name: String) -> String? { strings[name] }
    }

    private func command(_ name: String) -> String {
        MacProfileCollector.probeCommands()[name]!.joined(separator: " ")
    }

    private func fakeT2Runner() throws -> FakeRunner {
        FakeRunner(outputs: [
            command("bridge"): CommandResult(status: 0, output: try Fixtures.data("probes/bridge-t2.json")),
            command("wifi"): CommandResult(status: 0, output: try Fixtures.data("probes/airport-broadcom.json")),
            command("diskInfo"): CommandResult(status: 0, output: try Fixtures.data("probes/diskinfo-apfs.plist")),
            command("fileVault"): CommandResult(status: 0, output: try Fixtures.data("probes/fdesetup-on.txt")),
            command("sip"): CommandResult(status: 0, output: try Fixtures.data("probes/csrutil-enabled.txt")),
            command("snapshots"): CommandResult(status: 0, output: try Fixtures.data("probes/tmutil-two.txt")),
            MacProfileCollector.resizeLimitsCommand(container: "disk3").joined(separator: " "):
                CommandResult(status: 0, output: try Fixtures.data("probes/limits.plist")),
        ])
    }

    func testCollectorOnAT2Mac() throws {
        let collector = MacProfileCollector(
            runner: try fakeT2Runner(),
            sysctl: FakeSysctl(ints: ["kern.hv_vmm_present": 0],
                               strings: ["hw.model": "MacBookPro16,1",
                                         "machdep.cpu.brand_string": "Intel(R) Core(TM) i9-9880H CPU @ 2.30GHz"]),
            productVersion: { "15.1" })
        let profile = collector.collect()
        XCTAssertEqual(profile.probeErrors, [:])
        XCTAssertEqual(profile.hardware.arch, "x86_64")
        XCTAssertEqual(profile.hardware.bridge, .t2)
        XCTAssertEqual(profile.hardware.virtualMachine, false)
        XCTAssertEqual(profile.os.fileVault, true)
        XCTAssertEqual(profile.os.sip, .enabled)
        XCTAssertEqual(profile.disk.localSnapshots, 2)
        XCTAssertEqual(profile.disk.resizeLimits?.minimumSize, 180_000_000_000)
        XCTAssertEqual(profile.wifi?.vendor, "broadcom")
        XCTAssertEqual(MacClassifier.classify(profile).generation, .intelT2)
    }

    /// Failed probes leave nil fields and an error each, and the gate refuses.
    func testCollectorWithFailedProbes() {
        let collector = MacProfileCollector(
            runner: FakeRunner(outputs: [:]),
            sysctl: FakeSysctl(ints: [:], strings: [:]),
            productVersion: { "15.1" })
        let profile = collector.collect()
        XCTAssertEqual(profile.hardware.bridge, .unknown)
        XCTAssertNil(profile.hardware.virtualMachine)
        XCTAssertNil(profile.disk.filesystem)
        for key in ["bridge", "diskInfo", "kern.hv_vmm_present", "hw.model"] {
            XCTAssertNotNil(profile.probeErrors[key], key)
        }
        let gate = MoveEligibility.evaluate(profile, driveMode: true)
        XCTAssertTrue(gate.refusals.contains(.virtualUnknown))
        XCTAssertTrue(gate.refusals.contains(.generationUnknown))
        XCTAssertTrue(gate.refusals.contains(.bootDiskUnknown))
    }

    /// The output recorded on each hosted runner, replayed through the
    /// collector, gives the profile recorded on that runner.
    func testRecordedRunnerOutputReplays() throws {
        for runner in ["hosted-macos-15-arm64", "hosted-macos-15-intel"] {
            let dir = "probes/\(runner)/"
            var outputs: [String: CommandResult] = [:]
            for (name, command) in MacProfileCollector.probeCommands() {
                outputs[command.joined(separator: " ")] = CommandResult(status: 0, output: try Fixtures.data(dir + name))
            }
            let want = try Fixtures.profile(runner)
            let container = try XCTUnwrap(want.disk.containerReference)
            outputs[MacProfileCollector.resizeLimitsCommand(container: container).joined(separator: " ")] =
                CommandResult(status: 0, output: try Fixtures.data(dir + "resizeLimits"))

            struct Recorded: Decodable { var sysctl: [String: String] }
            let recorded = try JSONDecoder().decode(Recorded.self, from: Fixtures.data(dir + "sysctl.json"))
            var ints: [String: Int] = [:]
            var strings: [String: String] = [:]
            for (key, value) in recorded.sysctl where value != "unreadable" {
                if let number = Int(value) { ints[key] = number } else { strings[key] = value }
            }
            let collector = MacProfileCollector(runner: FakeRunner(outputs: outputs),
                                                sysctl: FakeSysctl(ints: ints, strings: strings),
                                                productVersion: { want.os.productVersion })
            var got = collector.collect()
            // The raw output came a few seconds after the profile, so the
            // free space moved a little.
            let free = try XCTUnwrap(got.disk.containerFree)
            XCTAssertLessThan(abs(free - (want.disk.containerFree ?? 0)), 1_000_000_000, runner)
            got.disk.containerFree = want.disk.containerFree
            XCTAssertEqual(got, want, runner)
        }
    }

    /// On a hosted runner the collector reads the real Mac.
    /// MACMOVE_LIVE_EXPECT is "arm64" or "x86_64"; set it to run this test.
    func testLiveProfileOnAHostedRunner() throws {
        guard let arch = ProcessInfo.processInfo.environment["MACMOVE_LIVE_EXPECT"] else {
            throw XCTSkip("MACMOVE_LIVE_EXPECT is not set")
        }
        let profile = MacProfileCollector.live().collect()
        XCTAssertEqual(profile.hardware.arch, arch)
        XCTAssertFalse(profile.hardware.model.isEmpty)
        // Hosted runners are VMs: the gate must say so, and refuse.
        XCTAssertEqual(profile.hardware.virtualMachine, true)
        let gate = MoveEligibility.evaluate(profile, driveMode: false)
        XCTAssertTrue(gate.refusals.contains(.virtualMac))
        XCTAssertEqual(profile.disk.filesystem, "apfs")
        XCTAssertNotNil(profile.disk.containerReference)
        XCTAssertNotEqual(profile.hardware.bridge, .unknown, "the bridge probe failed")
    }
}

import Foundation
#if canImport(Darwin)
import Darwin
#endif

/// Runs one command and returns its exit status and standard output.
public protocol CommandRunning {
    func run(_ arguments: [String]) -> CommandResult
}

public struct CommandResult: Equatable {
    public var status: Int32
    public var output: Data
    /// Standard error. Probes ignore it; the shrink report keeps it.
    public var errorOutput: Data

    public init(status: Int32, output: Data, errorOutput: Data = Data()) {
        self.status = status
        self.output = output
        self.errorOutput = errorOutput
    }

    public var text: String { String(decoding: output, as: UTF8.self) }
}

/// Reads sysctl values by name.
public protocol SysctlReading {
    func int(_ name: String) -> Int?
    func string(_ name: String) -> String?
}

/// Reads the Mac profile from the live system. All probes are read-only and
/// need no administrator rights. Nothing here changes the disk.
public struct MacProfileCollector {
    public var runner: CommandRunning
    public var sysctl: SysctlReading
    /// `sw_vers -productVersion`, injected for tests.
    public var productVersion: () -> String
    /// The volume whose APFS container the move shrinks: "/" on a real Mac.
    /// The disk-image rehearsal points it at the mounted image.
    public var volume: String

    public init(runner: CommandRunning, sysctl: SysctlReading, volume: String = "/",
                productVersion: @escaping () -> String) {
        self.runner = runner
        self.sysctl = sysctl
        self.volume = volume
        self.productVersion = productVersion
    }

    /// The probes by name. `raw` prints the output of each one, for fixtures.
    public static func probeCommands(volume: String = "/") -> [String: [String]] {
        [
            "bridge": ["/usr/sbin/system_profiler", "SPiBridgeDataType", "-json"],
            "wifi": ["/usr/sbin/system_profiler", "SPAirPortDataType", "-json"],
            "diskInfo": ["/usr/sbin/diskutil", "info", "-plist", volume],
            "fileVault": ["/usr/bin/fdesetup", "status"],
            "sip": ["/usr/bin/csrutil", "status"],
            "snapshots": ["/usr/bin/tmutil", "listlocalsnapshots", volume],
        ]
    }

    public static func resizeLimitsCommand(container: String) -> [String] {
        ["/usr/sbin/diskutil", "apfs", "resizeContainer", container, "limits", "-plist"]
    }

    public func collect() -> MacProfile {
        var errors: [String: String] = [:]

        // Hardware. hw.optional.arm64 is missing on older Intel Macs: 0.
        let arm64 = (sysctl.int("hw.optional.arm64") ?? 0) != 0
        let model = sysctl.string("hw.model") ?? ""
        if model.isEmpty { errors["hw.model"] = "sysctl failed" }
        let vmm = sysctl.int("kern.hv_vmm_present")
        if vmm == nil { errors["kern.hv_vmm_present"] = "sysctl failed" }

        var bridge = MacProfile.BridgeChip.unknown
        var bridgeName: String?
        if let output = probe("bridge", &errors) {
            do {
                (bridge, bridgeName) = try ProbeParsers.bridge(systemProfilerJSON: output)
            } catch {
                errors["bridge"] = "parse: \(error)"
            }
        }
        let hardware = MacProfile.Hardware(
            arch: arm64 ? "arm64" : "x86_64",
            translated: (sysctl.int("sysctl.proc_translated") ?? 0) == 1,
            model: model,
            cpuBrand: sysctl.string("machdep.cpu.brand_string"),
            bridge: bridge,
            bridgeName: bridgeName,
            virtualMachine: vmm.map { $0 != 0 })

        // Operating system.
        let fileVault = probe("fileVault", &errors).flatMap {
            ProbeParsers.fileVault(fdesetupStatus: String(decoding: $0, as: UTF8.self))
        }
        let sip = probe("sip", &errors).map {
            ProbeParsers.sip(csrutilStatus: String(decoding: $0, as: UTF8.self))
        } ?? .unknown
        let os = MacProfile.OperatingSystem(productVersion: productVersion(), fileVault: fileVault, sip: sip)

        // Disk.
        var disk = MacProfile.Disk(filesystem: nil)
        if let output = probe("diskInfo", &errors) {
            do { disk = try ProbeParsers.diskInfo(plist: output) } catch { errors["diskInfo"] = "parse: \(error)" }
        }
        if let container = disk.containerReference {
            let result = runner.run(Self.resizeLimitsCommand(container: container))
            if result.status == 0 {
                do {
                    disk.resizeLimits = try ProbeParsers.resizeLimits(plist: result.output)
                } catch {
                    errors["resizeLimits"] = "parse: \(error)"
                }
            } else {
                errors["resizeLimits"] = "exit \(result.status)"
            }
        }
        // tmutil exits non-zero when there are no snapshots on some
        // releases; the output still has the answer.
        let snapshots = runner.run(Self.probeCommands(volume: volume)["snapshots"]!)
        disk.localSnapshots = ProbeParsers.localSnapshotCount(tmutilList: snapshots.text)

        // Wi-Fi. A Mac with no Wi-Fi card (a hosted runner) gives nil.
        var wifi: MacProfile.Wifi?
        if let output = probe("wifi", &errors) {
            do { wifi = try ProbeParsers.wifi(systemProfilerJSON: output) } catch { errors["wifi"] = "parse: \(error)" }
        }

        return MacProfile(hardware: hardware, os: os, disk: disk, wifi: wifi, probeErrors: errors)
    }

    private func probe(_ name: String, _ errors: inout [String: String]) -> Data? {
        let result = runner.run(Self.probeCommands(volume: volume)[name]!)
        guard result.status == 0 else {
            errors[name] = "exit \(result.status)"
            return nil
        }
        return result.output
    }
}

// ── the live system ────────────────────────────────────────────────────────

/// Runs a command with `Process`, with no shell, and collects standard
/// output. Standard error goes to a temporary file, so a large error
/// output cannot block the child while this reads standard output.
public struct ProcessRunner: CommandRunning {
    public init() {}

    public func run(_ arguments: [String]) -> CommandResult {
        guard let executable = arguments.first else { return CommandResult(status: -1, output: Data()) }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: executable)
        process.arguments = Array(arguments.dropFirst())
        let pipe = Pipe()
        process.standardOutput = pipe
        let errorURL = FileManager.default.temporaryDirectory
            .appendingPathComponent("tunaos-mac-move-\(UUID().uuidString).stderr")
        FileManager.default.createFile(atPath: errorURL.path, contents: nil)
        defer { try? FileManager.default.removeItem(at: errorURL) }
        let errorHandle = try? FileHandle(forWritingTo: errorURL)
        process.standardError = errorHandle ?? FileHandle.nullDevice
        do {
            try process.run()
        } catch {
            return CommandResult(status: -1, output: Data())
        }
        let output = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        try? errorHandle?.close()
        let errorOutput = (try? Data(contentsOf: errorURL)) ?? Data()
        return CommandResult(status: process.terminationStatus, output: output, errorOutput: errorOutput)
    }
}

public struct LiveSysctl: SysctlReading {
    public init() {}

    public func int(_ name: String) -> Int? {
        #if canImport(Darwin)
        var value = Int32(0)
        var size = MemoryLayout<Int32>.size
        guard sysctlbyname(name, &value, &size, nil, 0) == 0 else { return nil }
        return Int(value)
        #else
        return nil
        #endif
    }

    public func string(_ name: String) -> String? {
        #if canImport(Darwin)
        var size = 0
        guard sysctlbyname(name, nil, &size, nil, 0) == 0, size > 0 else { return nil }
        var bytes = [UInt8](repeating: 0, count: size)
        let result = bytes.withUnsafeMutableBytes { sysctlbyname(name, $0.baseAddress, &size, nil, 0) }
        guard result == 0 else { return nil }
        let end = bytes.firstIndex(of: 0) ?? bytes.endIndex
        return String(decoding: bytes[..<end], as: UTF8.self)
        #else
        return nil
        #endif
    }
}

extension MacProfileCollector {
    /// The collector for this Mac.
    public static func live(volume: String = "/") -> MacProfileCollector {
        MacProfileCollector(runner: ProcessRunner(), sysctl: LiveSysctl(), volume: volume) {
            let version = ProcessInfo.processInfo.operatingSystemVersion
            return "\(version.majorVersion).\(version.minorVersion).\(version.patchVersion)"
        }
    }
}

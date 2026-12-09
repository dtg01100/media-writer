import Foundation

/// Decision D5 in macos/docs/MIGRATION.md: make the Linux ESP (TUNAESP) the
/// startup disk of an Intel Mac, from macOS, and say when the app must show
/// the Option-key walkthrough instead.
///
/// The order is the decided one:
///   1. `bless --mount <TUNAESP> --file <TUNAESP>/EFI/BOOT/BOOTX64.EFI --setBoot`;
///   2. if `bless --getBoot` does not name TUNAESP, `systemsetup -setstartupdisk`;
///   3. if `bless --getBoot` still does not name TUNAESP, the walkthrough.
///
/// A tool that exits 0 is not proof. rEFInd reports that `bless` can fail on a
/// non-Apple loader with SIP on, and `systemsetup` takes only a disk that
/// `-liststartupdisks` names. Only `bless --getBoot` naming the TUNAESP device
/// counts as "set". Both tools need root. The Intel VM E2E shows whether
/// macOS accepts the call with SIP on. It cannot show whether the firmware of
/// a real Mac obeys it (OpenCore reads the value there). That is Phase 2.
struct StartupDisk {
    /// One command and what it gave back.
    struct CommandResult: Equatable, Codable {
        var status: Int32
        var stdout: String
        var stderr: String
    }

    /// Runs one tool. The production runner is `ProcessRunner`. Tests inject
    /// a fake, so no test touches the startup disk of the machine.
    typealias Runner = (_ tool: String, _ arguments: [String]) -> CommandResult

    /// The partition to start from.
    struct Target: Equatable {
        /// BSD name of TUNAESP, for example `disk0s3`.
        var bsdName: String
        /// Where TUNAESP is mounted, for example `/Volumes/TUNAESP`.
        var mountPoint: String
        /// The loader on TUNAESP that the firmware starts.
        var loaderPath: String = "EFI/BOOT/BOOTX64.EFI"

        var devicePath: String { "/dev/" + bsdName }
        var loaderFullPath: String {
            (mountPoint as NSString).appendingPathComponent(loaderPath)
        }
    }

    enum Method: String, Codable {
        case bless
        case systemsetup
    }

    /// One try, kept for the log and the E2E evidence.
    struct Attempt: Equatable, Codable {
        var method: Method
        var set: CommandResult
        var getBoot: CommandResult
        /// The device that `bless --getBoot` named after this try.
        var bootDevice: String?
    }

    struct Outcome: Equatable, Codable {
        /// The method that made TUNAESP the startup disk, or nil when the
        /// app must show the walkthrough.
        var verifiedBy: Method?
        var attempts: [Attempt]

        var needsWalkthrough: Bool { verifiedBy == nil }
    }

    static let blessPath = "/usr/sbin/bless"
    static let systemsetupPath = "/usr/sbin/systemsetup"

    let runner: Runner

    init(runner: @escaping Runner = ProcessRunner.run) {
        self.runner = runner
    }

    func makeDefault(_ target: Target) -> Outcome {
        var attempts: [Attempt] = []

        let blessSet = runner(Self.blessPath, [
            "--mount", target.mountPoint,
            "--file", target.loaderFullPath,
            "--setBoot",
        ])
        attempts.append(verify(.bless, set: blessSet, target: target))
        if attempts.last?.bootDevice == target.devicePath {
            return Outcome(verifiedBy: .bless, attempts: attempts)
        }

        let systemsetupSet = runner(Self.systemsetupPath, ["-setstartupdisk", target.mountPoint])
        attempts.append(verify(.systemsetup, set: systemsetupSet, target: target))
        if attempts.last?.bootDevice == target.devicePath {
            return Outcome(verifiedBy: .systemsetup, attempts: attempts)
        }

        return Outcome(verifiedBy: nil, attempts: attempts)
    }

    private func verify(_ method: Method, set: CommandResult, target: Target) -> Attempt {
        let getBoot = runner(Self.blessPath, ["--getBoot"])
        let device = getBoot.status == 0 ? Self.parseGetBoot(getBoot.stdout) : nil
        return Attempt(method: method, set: set, getBoot: getBoot, bootDevice: device)
    }

    /// `bless --getBoot` prints one device path, for example `/dev/disk0s3`.
    /// Anything else (empty output, a message) is no answer.
    static func parseGetBoot(_ output: String) -> String? {
        let line = output
            .split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
        guard let line, line.hasPrefix("/dev/disk"),
              line.dropFirst("/dev/".count).allSatisfy({ $0.isLetter || $0.isNumber })
        else { return nil }
        return line
    }
}

/// Runs a tool with `Process` and collects its output.
enum ProcessRunner {
    static func run(_ tool: String, _ arguments: [String]) -> StartupDisk.CommandResult {
        let process = Process()
        let output = Pipe()
        let errors = Pipe()
        process.executableURL = URL(fileURLWithPath: tool)
        process.arguments = arguments
        process.standardOutput = output
        process.standardError = errors
        do {
            try process.run()
        } catch {
            return .init(status: -1, stdout: "", stderr: "\(error)")
        }
        let out = output.fileHandleForReading.readDataToEndOfFile()
        let err = errors.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return .init(status: process.terminationStatus,
                     stdout: String(decoding: out, as: UTF8.self),
                     stderr: String(decoding: err, as: UTF8.self))
    }
}

/// The command-line call site: `Bootsahi --make-startup-disk BSDNAME MOUNTPOINT`.
///
/// It prints the `Outcome` as one JSON line and exits 0 when `bless --getBoot`
/// names TUNAESP, 3 when the walkthrough is needed, and 2 on bad arguments.
/// The Intel VM E2E runs it with sudo over SSH. The Intel install flow calls
/// `StartupDisk.makeDefault` from its own elevated step.
enum StartupDiskCommand {
    static let flag = "--make-startup-disk"

    /// Returns the exit status when the arguments ask for this command, or nil.
    static func runIfRequested(_ arguments: [String],
                               runner: @escaping StartupDisk.Runner = ProcessRunner.run,
                               print emit: (String) -> Void = { Swift.print($0) }) -> Int32? {
        guard let index = arguments.firstIndex(of: flag) else { return nil }
        let rest = Array(arguments.dropFirst(index + 1))
        guard rest.count >= 2,
              !rest[0].isEmpty, rest[0].allSatisfy({ $0.isLetter || $0.isNumber }),
              rest[1].hasPrefix("/")
        else {
            emit(#"{"error":"usage: --make-startup-disk BSDNAME MOUNTPOINT"}"#)
            return 2
        }
        let outcome = StartupDisk(runner: runner)
            .makeDefault(.init(bsdName: rest[0], mountPoint: rest[1]))
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        if let data = try? encoder.encode(outcome) {
            emit(String(decoding: data, as: UTF8.self))
        }
        return outcome.needsWalkthrough ? 3 : 0
    }
}

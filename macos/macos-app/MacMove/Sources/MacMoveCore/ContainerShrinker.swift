import Foundation

/// One partition from `diskutil list -plist <disk>`.
public struct PartitionInfo: Codable, Equatable {
    public var identifier: String
    /// The partition type, for example "Apple_APFS", "EFI" or
    /// "Microsoft Basic Data".
    public var content: String?
    public var name: String?
    public var bytes: Int64?
    /// The GPT partition GUID (DiskUUID), the PARTUUID that Linux sees.
    public var uuid: String?

    public init(identifier: String, content: String?, name: String?, bytes: Int64?, uuid: String? = nil) {
        self.identifier = identifier
        self.content = content
        self.name = name
        self.bytes = bytes
        self.uuid = uuid
    }
}

extension ProbeParsers {
    /// The partitions of `disk` from `diskutil list -plist <disk>`.
    public static func partitions(listPlist data: Data, disk: String) throws -> [PartitionInfo] {
        let dict = try plistDictionary(data)
        guard let all = dict["AllDisksAndPartitions"] as? [[String: Any]] else {
            throw ParseError.missingKey("AllDisksAndPartitions")
        }
        guard let entry = all.first(where: { $0["DeviceIdentifier"] as? String == disk }) else {
            throw ParseError.missingKey(disk)
        }
        return (entry["Partitions"] as? [[String: Any]] ?? []).compactMap { part in
            guard let identifier = part["DeviceIdentifier"] as? String else { return nil }
            return PartitionInfo(identifier: identifier,
                                 content: part["Content"] as? String,
                                 name: part["VolumeName"] as? String,
                                 bytes: int64(part["Size"]),
                                 uuid: part["DiskUUID"] as? String)
        }
    }
}

/// What the shrink did, for the log and the rehearsal job.
public struct ShrinkReport: Codable, Equatable {
    public enum Outcome: String, Codable, Equatable {
        /// The resize ran, and TUNAESP and TUNABOX are on the disk.
        case done
        /// A guard stopped it before any change.
        case refused
        /// diskutil failed, or the result is not what the plan says.
        case failed
    }

    public var outcome: Outcome
    /// A code for `refused` and `failed`, never UI text.
    public var reason: String?
    public var command: [String]?
    public var thinExit: Int32?
    public var resizeExit: Int32?
    public var resizeOutput: String?
    public var resizeError: String?
    public var partitionsAfter: [PartitionInfo]
    /// Intel, after a good resize: the roles and PARTUUIDs for
    /// `<TUNAESP>/bootsahi/stub_info.json`, which the x86_64 bootstrap reads.
    public var stubInfo: StubInfo?

    public init(outcome: Outcome, reason: String? = nil, command: [String]? = nil, thinExit: Int32? = nil,
                resizeExit: Int32? = nil, resizeOutput: String? = nil, resizeError: String? = nil,
                partitionsAfter: [PartitionInfo] = []) {
        self.outcome = outcome
        self.reason = reason
        self.command = command
        self.thinExit = thinExit
        self.resizeExit = resizeExit
        self.resizeOutput = resizeOutput
        self.resizeError = resizeError
        self.partitionsAfter = partitionsAfter
    }
}

/// Runs the plan's one `resizeContainer` call on Intel. It needs
/// administrator rights. It changes the disk, so it has guards:
///
/// - the plan must have a command (Apple silicon has none: the asahi
///   backend partitions);
/// - each physical store of the container must be on `wholeDisk`, the disk
///   the caller names. The rehearsal names its disk image, so a bug cannot
///   reach the runner's boot disk.
public struct ContainerShrinker {
    public var runner: CommandRunning

    public init(runner: CommandRunning) {
        self.runner = runner
    }

    public static func thinCommand(volume: String, bytes: Int64) -> [String] {
        // Urgency 4, the highest: thin until `bytes` are free, or no snapshot is left.
        ["/usr/bin/tmutil", "thinlocalsnapshots", volume, "\(bytes)", "4"]
    }

    public func shrink(plan: SpacePlan, profile: MacProfile, wholeDisk: String, volume: String) -> ShrinkReport {
        guard let command = plan.resizeCommand else {
            return ShrinkReport(outcome: .refused, reason: "no-resize-command")
        }
        let stores = profile.disk.physicalStores
        guard !stores.isEmpty, stores.allSatisfy({ Self.isPartition($0, of: wholeDisk) }) else {
            return ShrinkReport(outcome: .refused, reason: "container-not-on-named-disk", command: command)
        }
        guard command.count > 3, command[3] == profile.disk.containerReference else {
            return ShrinkReport(outcome: .refused, reason: "command-names-another-container", command: command)
        }

        var thinExit: Int32?
        if plan.thinSnapshotsFirst {
            thinExit = runner.run(Self.thinCommand(volume: volume, bytes: plan.linuxSpaceBytes)).status
        }
        let result = runner.run(command)
        let partitions = (try? ProbeParsers.partitions(
            listPlist: runner.run(["/usr/sbin/diskutil", "list", "-plist", wholeDisk]).output,
            disk: wholeDisk)) ?? []
        var report = ShrinkReport(outcome: .done, command: command, thinExit: thinExit,
                                  resizeExit: result.status, resizeOutput: result.text,
                                  resizeError: String(decoding: result.errorOutput, as: UTF8.self),
                                  partitionsAfter: partitions)
        if result.status != 0 {
            report.outcome = .failed
            report.reason = "resize-exit-nonzero"
        } else if !Self.matches(plan: plan, partitions: partitions) {
            report.outcome = .failed
            report.reason = "partitions-do-not-match-plan"
        } else if let stub = StubInfo(partitions: partitions) {
            report.stubInfo = stub
        } else {
            report.outcome = .failed
            report.reason = "missing-partuuid"
        }
        return report
    }

    /// "disk4s2" is a partition of "disk4"; "disk40s2" is not.
    static func isPartition(_ identifier: String, of disk: String) -> Bool {
        guard identifier.hasPrefix(disk + "s") else { return false }
        return Int(identifier.dropFirst(disk.count + 1)) != nil
    }

    /// TUNAESP, TUNABOX and TUNAROOT exist once each, in the plan's order,
    /// after the APFS container.
    static func matches(plan: SpacePlan, partitions: [PartitionInfo]) -> Bool {
        let names = partitions.map { $0.name ?? "" }
        guard let apfs = partitions.lastIndex(where: { $0.content == "Apple_APFS" }),
              names.filter({ $0 == "TUNAESP" }).count == 1,
              names.filter({ $0 == "TUNABOX" }).count == 1,
              names.filter({ $0 == "TUNAROOT" }).count == 1,
              let esp = names.firstIndex(of: "TUNAESP"),
              let box = names.firstIndex(of: "TUNABOX"),
              let root = names.firstIndex(of: "TUNAROOT") else {
            return false
        }
        return apfs < esp && esp < box && box < root
    }
}

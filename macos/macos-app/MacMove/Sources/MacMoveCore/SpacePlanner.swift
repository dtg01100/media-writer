import Foundation

/// What the person chose: the sum of the selected categories, and the slider.
public struct PlanRequest: Codable, Equatable {
    /// The bytes of all selected categories (the export into the box).
    public var exportBytes: Int64
    /// "Space for Linux": the bytes that macOS gives up in total. nil lets
    /// the planner choose.
    public var linuxSpaceBytes: Int64?

    public init(exportBytes: Int64, linuxSpaceBytes: Int64? = nil) {
        self.exportBytes = exportBytes
        self.linuxSpaceBytes = linuxSpaceBytes
    }
}

/// Copy in at once, or bridge first.
public enum ImportMode: String, Codable, Equatable {
    /// The first Linux start copies the box into the home folder, then
    /// Linux deletes the box. The default.
    case copyIn = "copy-in"
    /// The first Linux start bind-mounts the box folders. Some files stay in
    /// the box until Linux has copied them. Only when the space is too small
    /// for copy-in.
    case bridge
}

public struct PlannedPartition: Codable, Equatable {
    public enum Role: String, Codable, Equatable {
        /// Apple silicon: the stub APFS container that the asahi backend makes.
        case stub
        /// TUNAESP on Intel, the Asahi ESP on Apple silicon.
        case esp
        /// TUNABOX, the exFAT moving box.
        case box
        /// The Linux root. On Intel, TUNAROOT: a FAT32 placeholder that the
        /// x86_64 bootstrap clears, types as Linux and formats. The bootstrap
        /// installs only into a partition whose PARTUUID the app recorded, so
        /// the app makes it in the same resize. On Apple silicon the asahi
        /// backend makes it.
        case root
    }

    public var role: Role
    public var name: String?
    public var bytes: Int64

    public init(role: Role, name: String?, bytes: Int64) {
        self.role = role
        self.name = name
        self.bytes = bytes
    }
}

public struct SpacePlan: Codable, Equatable {
    public var generation: MacGeneration
    public var mode: ImportMode
    /// The container today, and after the shrink.
    public var containerBytes: Int64
    public var newContainerBytes: Int64
    /// The space for Linux, in disk order after the container.
    public var partitions: [PlannedPartition]
    /// Free space that macOS keeps after the shrink.
    public var macOSFreeAfterBytes: Int64
    /// Time Machine local snapshots exist. The app thins them, with consent,
    /// before the shrink.
    public var thinSnapshotsFirst: Bool
    /// Intel: the one `diskutil apfs resizeContainer` call with triplets.
    /// nil on Apple silicon: the asahi backend shrinks and partitions.
    public var resizeCommand: [String]?

    public var linuxSpaceBytes: Int64 { partitions.reduce(0) { $0 + $1.bytes } }
}

public enum PlanRefusal: Codable, Equatable {
    /// The Mac itself is refused. The codes come from MoveEligibility.
    case notEligible([MoveRefusal])
    /// diskutil gave no resize limits.
    case noResizeLimits
    /// Even bridge mode does not fit. `shortBytes` is what the person must
    /// free or leave out. `snapshots` tells the UI to offer the thin step.
    case tooSmall(shortBytes: Int64, snapshots: Bool)
    /// The slider asks for more than the planner can give, or less than it needs.
    case requestOutOfRange(minimumBytes: Int64, maximumBytes: Int64)
}

public enum PlanResult: Codable, Equatable {
    case plan(SpacePlan)
    case refused(PlanRefusal)
}

/// A pure function from the Mac profile and the selection to a plan or a
/// refusal with reasons. It runs nothing. The dry run is the profile's
/// `resizeContainer limits`, which is read-only.
public enum SpacePlanner {
    public static let gigabyte: Int64 = 1_000_000_000
    public static let megabyte: Int64 = 1_000_000

    /// Free space that macOS keeps for its own updates. The asahi-installer
    /// uses the same value (MIN_FREE_OS).
    public static let macOSFreeFloor: Int64 = 38 * gigabyte
    /// The smallest Linux root: the OS, a second deployment for an update,
    /// and room to start.
    public static let linuxRootMinimum: Int64 = 30 * gigabyte
    /// TUNAESP on Intel.
    public static let intelESPBytes: Int64 = 600 * megabyte
    /// What the asahi backend makes besides the root (stub container and ESP).
    public static let appleSiliconStubBytes: Int64 = 2_500 * megabyte
    public static let appleSiliconESPBytes: Int64 = 500 * megabyte
    /// exFAT overhead and a margin for files that grow during the export.
    public static let boxMarginBytes: Int64 = 1 * gigabyte
    public static let boxMinimumBytes: Int64 = 1 * gigabyte

    public static func boxBytes(forExport exportBytes: Int64) -> Int64 {
        let overhead = exportBytes / 100 // exFAT clusters and directories
        return max(boxMinimumBytes, exportBytes + overhead + boxMarginBytes)
    }

    public static func plan(_ profile: MacProfile, _ request: PlanRequest, driveMode: Bool,
                            imageRehearsal: Bool = false) -> PlanResult {
        let eligibility = MoveEligibility.evaluate(profile, driveMode: driveMode, imageRehearsal: imageRehearsal)
        guard eligibility.isEligible else { return .refused(.notEligible(eligibility.refusals)) }
        guard let limits = profile.disk.resizeLimits, let container = profile.disk.containerReference else {
            return .refused(.noResizeLimits)
        }
        let generation = eligibility.macClass.generation
        // The disk-image rehearsal tests diskutil's triplets on both CPUs, so
        // it always plans the Intel layout. On a real Apple silicon Mac the
        // asahi backend partitions.
        let asahiLayout = generation == .appleSilicon && !imageRehearsal
        let snapshots = (profile.disk.localSnapshots ?? 0) > 0

        // The smallest container that diskutil accepts and that keeps the
        // macOS floor free.
        let used = profile.disk.containerFree.map { limits.currentSize - $0 } ?? limits.minimumSize
        let floor = max(limits.preferredMinimumSize ?? limits.minimumSize, used + macOSFreeFloor)
        let available = max(0, limits.currentSize - floor)

        let fixed: [PlannedPartition]
        switch asahiLayout {
        case true:
            fixed = [PlannedPartition(role: .stub, name: nil, bytes: appleSiliconStubBytes),
                     PlannedPartition(role: .esp, name: nil, bytes: appleSiliconESPBytes)]
        case false:
            fixed = [PlannedPartition(role: .esp, name: "TUNAESP", bytes: intelESPBytes)]
        }
        let fixedBytes = fixed.reduce(0) { $0 + $1.bytes }
        let box = boxBytes(forExport: request.exportBytes)
        let bridgeNeed = fixedBytes + box + linuxRootMinimum
        let copyInNeed = bridgeNeed + request.exportBytes

        let linuxSpace: Int64
        if let wanted = request.linuxSpaceBytes {
            guard wanted >= bridgeNeed, wanted <= available else {
                if available < bridgeNeed {
                    return .refused(.tooSmall(shortBytes: bridgeNeed - available, snapshots: snapshots))
                }
                return .refused(.requestOutOfRange(minimumBytes: bridgeNeed, maximumBytes: available))
            }
            linuxSpace = wanted
        } else {
            guard available >= bridgeNeed else {
                return .refused(.tooSmall(shortBytes: bridgeNeed - available, snapshots: snapshots))
            }
            // Give Linux what copy-in needs, and half of what is left on top.
            // macOS keeps the other half.
            let base = min(available, copyInNeed)
            linuxSpace = base + (available - base) / 2
        }
        // Copy-in is the default; bridge only when the space is too small.
        let mode: ImportMode = linuxSpace >= copyInNeed ? .copyIn : .bridge
        let root = linuxSpace - fixedBytes - box

        var partitions = fixed
        // Intel disk order: TUNAESP, TUNABOX, TUNAROOT. Apple silicon:
        // stub, ESP, root, box (the asahi backend keeps its own order).
        if asahiLayout {
            partitions.append(PlannedPartition(role: .root, name: nil, bytes: root))
            partitions.append(PlannedPartition(role: .box, name: "TUNABOX", bytes: box))
        } else {
            partitions.append(PlannedPartition(role: .box, name: "TUNABOX", bytes: box))
            partitions.append(PlannedPartition(role: .root, name: "TUNAROOT", bytes: root))
        }
        let newContainer = limits.currentSize - linuxSpace
        let freeAfter = profile.disk.containerFree.map { $0 - linuxSpace }
            ?? (newContainer - used)

        return .plan(SpacePlan(
            generation: generation,
            mode: mode,
            containerBytes: limits.currentSize,
            newContainerBytes: newContainer,
            partitions: partitions,
            macOSFreeAfterBytes: freeAfter,
            thinSnapshotsFirst: snapshots,
            resizeCommand: asahiLayout ? nil
                : intelResizeCommand(container: container, newContainerBytes: newContainer, partitions: partitions)))
    }

    /// `diskutil apfs resizeContainer <c> <size> <format> <name> <size> ...`.
    /// One call makes all three partitions. TUNAROOT is last, with size 0:
    /// the rest of the space that macOS gives up.
    public static func intelResizeCommand(container: String, newContainerBytes: Int64,
                                          partitions: [PlannedPartition]) -> [String] {
        var command = ["/usr/sbin/diskutil", "apfs", "resizeContainer", container, "\(newContainerBytes)B"]
        for partition in partitions {
            switch partition.role {
            case .esp:
                command += ["MS-DOS FAT32", partition.name ?? "TUNAESP", "\(partition.bytes)B"]
            case .box:
                command += ["ExFAT", partition.name ?? "TUNABOX", "\(partition.bytes)B"]
            case .root:
                // A FAT32 placeholder, not free space: the bootstrap needs a
                // PARTUUID for it. (diskutil refuses a "free %noformat%"
                // triplet here, hosted macos-15-intel, PR #144.)
                command += ["MS-DOS FAT32", partition.name ?? "TUNAROOT", "0"]
            case .stub:
                break
            }
        }
        return command
    }
}

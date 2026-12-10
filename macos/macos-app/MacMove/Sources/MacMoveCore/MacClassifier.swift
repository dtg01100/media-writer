import Foundation

/// The Mac generations of the move flow. Each one has its own Apple
/// steps, disk layout and blockers.
public enum MacGeneration: String, Codable, Equatable, CaseIterable {
    /// Intel with no T2 chip (2012 to 2017, and the iMac19,x of 2019). A T1
    /// Mac is in this class too.
    case intelNoT2 = "intel-no-t2"
    /// Intel with the T2 Security Chip (2018 to 2020).
    case intelT2 = "intel-t2"
    case appleSilicon = "apple-silicon"
    /// The probes cannot tell. The flow refuses.
    case unknown
}

/// The Apple silicon chip family, from `machdep.cpu.brand_string`.
public enum AppleChip: String, Codable, Equatable {
    case m1, m2, m3
    case m4OrLater = "m4-or-later"
    case unknown
}

/// The result of the classifier: the generation, the chip on Apple silicon,
/// and whether macOS runs in a virtual machine.
public struct MacClass: Codable, Equatable {
    public var generation: MacGeneration
    public var chip: AppleChip?
    /// nil when `kern.hv_vmm_present` could not be read.
    public var virtual: Bool?

    public init(generation: MacGeneration, chip: AppleChip? = nil, virtual: Bool?) {
        self.generation = generation
        self.chip = chip
        self.virtual = virtual
    }
}

public enum MacClassifier {
    /// Classifies from the bridge chip probe and the CPU, never from `hw.model`
    /// alone. dockur/macos reports `iMacPro1,1` (a T2 model) with no T2.
    public static func classify(_ profile: MacProfile) -> MacClass {
        let hw = profile.hardware
        switch hw.arch {
        case "arm64":
            return MacClass(generation: .appleSilicon, chip: chip(fromBrand: hw.cpuBrand),
                            virtual: hw.virtualMachine)
        case "x86_64":
            let generation: MacGeneration
            switch hw.bridge {
            case .none, .t1: generation = .intelNoT2
            case .t2: generation = .intelT2
            case .other, .unknown: generation = .unknown
            }
            return MacClass(generation: generation, virtual: hw.virtualMachine)
        default:
            return MacClass(generation: .unknown, virtual: hw.virtualMachine)
        }
    }

    /// "Apple M2 Pro" gives `.m2`. "Apple M1 (Virtual)" gives `.m1`.
    public static func chip(fromBrand brand: String?) -> AppleChip {
        guard let brand else { return .unknown }
        let words = brand.split(whereSeparator: { $0 == " " || $0 == "(" || $0 == ")" })
        guard let index = words.firstIndex(where: { $0.hasPrefix("M") && Int($0.dropFirst()) != nil }),
              let number = Int(words[index].dropFirst()),
              words[..<index].contains("Apple") else {
            return .unknown
        }
        switch number {
        case 1: return .m1
        case 2: return .m2
        case 3: return .m3
        case 4...: return .m4OrLater
        default: return .unknown
        }
    }

    /// Classifies the bridge chip from the name that `SPiBridgeDataType`
    /// reports, for example "Apple T2 Security Chip".
    public static func bridge(fromName name: String?) -> MacProfile.BridgeChip {
        guard let name, !name.isEmpty else { return .none }
        let words = Set(name.split(separator: " ").map(String.init))
        if words.contains("T2") { return .t2 }
        if words.contains("T1") { return .t1 }
        return .other
    }
}

/// Why the move flow cannot start on this Mac. The UI maps each code to a
/// sentence; tests check codes, never sentences.
public enum MoveRefusal: String, Codable, Equatable, CaseIterable {
    /// macOS runs in a virtual machine, and the app is not in Drive mode.
    case virtualMac = "virtual-mac"
    /// `kern.hv_vmm_present` could not be read.
    case virtualUnknown = "virtual-unknown"
    case generationUnknown = "generation-unknown"
    /// Apple silicon M3: Asahi support is initial work only.
    case chipNotYet = "chip-not-yet"
    /// Apple silicon M4 or later, or a chip this code does not know.
    case chipUnsupported = "chip-unsupported"
    /// Asahi needs macOS 13.5 or later on Apple silicon.
    case macOSTooOld = "macos-too-old"
    case bootDiskNotAPFS = "boot-disk-not-apfs"
    case fusionDrive = "fusion-drive"
    case externalBootDisk = "external-boot-disk"
    case bootDiskUnknown = "boot-disk-unknown"
}

/// Facts that do not stop the move but change what the app says or does.
public enum MoveNote: String, Codable, Equatable, CaseIterable {
    /// A Broadcom Wi-Fi chip: some images need the closed `wl` driver.
    case broadcomWifi = "broadcom-wifi"
    /// FileVault is on: LUKS for the Linux root is on by default, and the
    /// moving box is not encrypted.
    case fileVaultOn = "filevault-on"
    /// Intel T2: the Startup Security Utility step in macOS Recovery.
    case t2SecurityStep = "t2-security-step"
    /// Apple silicon: the recoveryOS approval of Permissive Security.
    case recoveryApproval = "recovery-approval"
    /// Intel: the default OS needs `bless`, or the Option-key walkthrough.
    case intelDefaultBoot = "intel-default-boot"
    /// Time Machine local snapshots can block the shrink.
    case localSnapshots = "local-snapshots"
    /// A virtual Mac that the app accepts only because Drive mode is on.
    case virtualDriveMode = "virtual-drive-mode"
}

public struct MoveEligibility: Codable, Equatable {
    public var macClass: MacClass
    public var refusals: [MoveRefusal]
    public var notes: [MoveNote]

    public var isEligible: Bool { refusals.isEmpty }

    /// The lowest macOS for the Asahi flow (asahi-installer).
    public static let appleSiliconMinimumMacOS = [13, 5]

    /// - Parameter driveMode: the E2E Drive mode is on. Only then does the
    ///   app accept a virtual Mac.
    /// - Parameter imageRehearsal: the container is on a disk image that the
    ///   rehearsal made (an external disk to macOS). Only the disk-image
    ///   rehearsal sets it.
    public static func evaluate(_ profile: MacProfile, driveMode: Bool,
                                imageRehearsal: Bool = false) -> MoveEligibility {
        let macClass = MacClassifier.classify(profile)
        var refusals: [MoveRefusal] = []
        var notes: [MoveNote] = []

        switch macClass.virtual {
        case .some(true):
            if driveMode { notes.append(.virtualDriveMode) } else { refusals.append(.virtualMac) }
        case .some(false):
            break
        case .none:
            refusals.append(.virtualUnknown)
        }

        switch macClass.generation {
        case .unknown:
            refusals.append(.generationUnknown)
        case .appleSilicon:
            switch macClass.chip ?? .unknown {
            case .m1, .m2: break
            case .m3: refusals.append(.chipNotYet)
            case .m4OrLater, .unknown: refusals.append(.chipUnsupported)
            }
            if !versionAtLeast(profile.os.productVersion, appleSiliconMinimumMacOS) {
                refusals.append(.macOSTooOld)
            }
            notes.append(.recoveryApproval)
        case .intelT2:
            notes.append(.t2SecurityStep)
            notes.append(.intelDefaultBoot)
        case .intelNoT2:
            notes.append(.intelDefaultBoot)
        }

        let disk = profile.disk
        if let filesystem = disk.filesystem {
            if filesystem.lowercased() != "apfs" { refusals.append(.bootDiskNotAPFS) }
        } else {
            refusals.append(.bootDiskUnknown)
        }
        if disk.fusion == true { refusals.append(.fusionDrive) }
        if disk.internal == false, !imageRehearsal { refusals.append(.externalBootDisk) }
        if disk.filesystem != nil, disk.containerReference == nil, !refusals.contains(.bootDiskNotAPFS) {
            refusals.append(.bootDiskUnknown)
        }

        if profile.os.fileVault == true { notes.append(.fileVaultOn) }
        if (disk.localSnapshots ?? 0) > 0 { notes.append(.localSnapshots) }
        if profile.wifi?.vendor == "broadcom", macClass.generation != .appleSilicon {
            notes.append(.broadcomWifi)
        }
        return MoveEligibility(macClass: macClass, refusals: refusals, notes: notes)
    }

    /// "13.5.1" against [13, 5]. A version that does not parse is too old.
    static func versionAtLeast(_ version: String, _ minimum: [Int]) -> Bool {
        let parts = version.split(separator: ".").map { Int($0) }
        guard !parts.isEmpty, !parts.contains(where: { $0 == nil }) else { return false }
        let numbers = parts.compactMap { $0 }
        for (index, want) in minimum.enumerated() {
            let have = index < numbers.count ? numbers[index] : 0
            if have != want { return have > want }
        }
        return true
    }
}

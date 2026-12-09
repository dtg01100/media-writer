import Foundation

/// One record of everything the move flow needs to know about this Mac.
/// The collector writes
/// it; the classifier, the planner and the UI read only this record. Thus a
/// test can feed a profile of any generation without that Mac.
///
/// Every probe can fail. A failed probe leaves its field nil and adds an entry
/// to `probeErrors`; the classifier treats nil as "unknown" and fails closed.
public struct MacProfile: Codable, Equatable {
    public static let currentVersion = 1

    public var version: Int
    public var hardware: Hardware
    public var os: OperatingSystem
    public var disk: Disk
    public var wifi: Wifi?
    /// Probe name to a short technical reason, for the log. Never shown as UI text.
    public var probeErrors: [String: String]

    public init(version: Int = MacProfile.currentVersion,
                hardware: Hardware,
                os: OperatingSystem,
                disk: Disk,
                wifi: Wifi? = nil,
                probeErrors: [String: String] = [:]) {
        self.version = version
        self.hardware = hardware
        self.os = os
        self.disk = disk
        self.wifi = wifi
        self.probeErrors = probeErrors
    }

    public struct Hardware: Codable, Equatable {
        /// "arm64" or "x86_64": the CPU, not this process. From
        /// `hw.optional.arm64`, which stays 1 under Rosetta.
        public var arch: String
        /// `sysctl.proc_translated`: this process runs under Rosetta.
        public var translated: Bool
        /// `hw.model`, for example "MacBookPro16,1". Never enough alone: the
        /// dockur/macos VM reports "iMacPro1,1", a T2 model, with no T2 chip.
        public var model: String
        /// `machdep.cpu.brand_string`, for example "Apple M2 Pro" or
        /// "Intel(R) Core(TM) i7-8850H CPU @ 2.60GHz".
        public var cpuBrand: String?
        /// From `system_profiler SPiBridgeDataType`.
        public var bridge: BridgeChip
        /// The name that `SPiBridgeDataType` reports, for the log.
        public var bridgeName: String?
        /// `kern.hv_vmm_present`. nil when the probe failed.
        public var virtualMachine: Bool?

        public init(arch: String, translated: Bool = false, model: String, cpuBrand: String? = nil,
                    bridge: BridgeChip, bridgeName: String? = nil, virtualMachine: Bool?) {
            self.arch = arch
            self.translated = translated
            self.model = model
            self.cpuBrand = cpuBrand
            self.bridge = bridge
            self.bridgeName = bridgeName
            self.virtualMachine = virtualMachine
        }
    }

    /// The Apple bridge chip of an Intel Mac. Apple silicon Macs report none.
    public enum BridgeChip: String, Codable, Equatable {
        /// The probe ran and found no bridge chip.
        case none
        /// The T1 (Touch Bar models of 2016 and 2017). It does not guard boot,
        /// so a T1 Mac is in the "Intel, no T2" class.
        case t1
        /// The T2 Security Chip (2018 to 2020).
        case t2
        /// A bridge chip with a name this code does not know.
        case other
        /// The probe failed.
        case unknown
    }

    public struct OperatingSystem: Codable, Equatable {
        /// `sw_vers -productVersion`, for example "15.1".
        public var productVersion: String
        /// `fdesetup status`. nil when the probe failed.
        public var fileVault: Bool?
        /// `csrutil status`.
        public var sip: SIPState

        public init(productVersion: String, fileVault: Bool?, sip: SIPState) {
            self.productVersion = productVersion
            self.fileVault = fileVault
            self.sip = sip
        }
    }

    public enum SIPState: String, Codable, Equatable {
        case enabled, disabled, custom, unknown
    }

    public struct Disk: Codable, Equatable {
        /// `FilesystemType` of the boot volume: "apfs" or "hfs".
        public var filesystem: String?
        /// `Fusion` of the boot volume.
        public var fusion: Bool?
        /// `Internal` of the boot volume. A Mac that starts from an external
        /// disk is out of scope.
        public var `internal`: Bool?
        /// `SolidState` of the boot volume.
        public var solidState: Bool?
        /// The APFS container of the boot volume, for example "disk3".
        public var containerReference: String?
        /// The physical stores of that container, for example ["disk0s2"].
        public var physicalStores: [String]
        public var containerSize: Int64?
        public var containerFree: Int64?
        /// `diskutil apfs resizeContainer <container> limits -plist`.
        public var resizeLimits: ResizeLimits?
        /// Time Machine local snapshots (`tmutil listlocalsnapshots /`).
        public var localSnapshots: Int?

        public init(filesystem: String?, fusion: Bool? = nil, internal: Bool? = nil, solidState: Bool? = nil,
                    containerReference: String? = nil, physicalStores: [String] = [],
                    containerSize: Int64? = nil, containerFree: Int64? = nil,
                    resizeLimits: ResizeLimits? = nil, localSnapshots: Int? = nil) {
            self.filesystem = filesystem
            self.fusion = fusion
            self.internal = `internal`
            self.solidState = solidState
            self.containerReference = containerReference
            self.physicalStores = physicalStores
            self.containerSize = containerSize
            self.containerFree = containerFree
            self.resizeLimits = resizeLimits
            self.localSnapshots = localSnapshots
        }
    }

    /// The valid range for a live shrink of the boot container. All sizes in bytes.
    public struct ResizeLimits: Codable, Equatable {
        public var currentSize: Int64
        /// The smallest size diskutil accepts.
        public var minimumSize: Int64
        /// The smallest size that keeps diskutil's own safety margin, when it
        /// reports one. The planner uses this one first.
        public var preferredMinimumSize: Int64?
        public var maximumSize: Int64?

        public init(currentSize: Int64, minimumSize: Int64, preferredMinimumSize: Int64? = nil, maximumSize: Int64? = nil) {
            self.currentSize = currentSize
            self.minimumSize = minimumSize
            self.preferredMinimumSize = preferredMinimumSize
            self.maximumSize = maximumSize
        }
    }

    public struct Wifi: Codable, Equatable {
        /// `spairport_wireless_card_type`, for example "Wi-Fi (0x14E4, 0x7BF)".
        public var cardType: String?
        public var firmware: String?
        public var interface: String?
        /// "broadcom" when the PCI vendor is 0x14E4, else "other".
        public var vendor: String?

        public init(cardType: String?, firmware: String? = nil, interface: String? = nil, vendor: String? = nil) {
            self.cardType = cardType
            self.firmware = firmware
            self.interface = interface
            self.vendor = vendor
        }
    }
}

extension MacProfile {
    /// Pretty, stable JSON (sorted keys), for fixtures and the log.
    public func jsonData() throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        return try encoder.encode(self)
    }

    public static func decode(_ data: Data) throws -> MacProfile {
        try JSONDecoder().decode(MacProfile.self, from: data)
    }
}

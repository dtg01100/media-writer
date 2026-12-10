import Foundation

/// `<TUNAESP>/bootsahi/stub_info.json` on an Intel Mac: the role and the
/// PARTUUID of each partition that the shrink made. The x86_64 bootstrap
/// (macos/bootstrap-x86_64) resolves its install target from these PARTUUIDs
/// only, never from a device name, as the agent does on Apple silicon.
public struct StubInfo: Codable, Equatable {
    public struct Partition: Codable, Equatable {
        public var name: String
        public var role: String
        public var uuid: String
    }

    public var partitions: [Partition]

    /// The roles of the three Intel partitions, by volume name.
    static let roles = ["TUNAESP": "esp", "TUNABOX": "box", "TUNAROOT": "target"]

    /// nil when any of the three partitions has no PARTUUID.
    public init?(partitions found: [PartitionInfo]) {
        var result: [Partition] = []
        for name in ["TUNAESP", "TUNABOX", "TUNAROOT"] {
            guard let part = found.first(where: { $0.name == name }),
                  let uuid = part.uuid, !uuid.isEmpty, let role = Self.roles[name] else {
                return nil
            }
            // udev names /dev/disk/by-partuuid entries in lower case, and the
            // agent resolves the recorded uuid literally, so store it lower case
            // even though diskutil reports DiskUUID in upper case.
            result.append(Partition(name: name, role: role, uuid: uuid.lowercased()))
        }
        partitions = result
    }
}

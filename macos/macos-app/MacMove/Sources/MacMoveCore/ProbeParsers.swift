import Foundation

/// Pure parsers for the output of each macOS probe. The collector runs the
/// commands; these functions turn their output into profile fields. Thus the
/// tests feed recorded output from real Macs and runners, on any host.
public enum ProbeParsers {
    public enum ParseError: Error, Equatable {
        case notJSON
        case notPlist
        case missingKey(String)
    }

    // ── system_profiler SPiBridgeDataType -json ────────────────────────────

    /// The bridge chip and its reported name. An empty data type is `.none`.
    public static func bridge(systemProfilerJSON data: Data) throws -> (MacProfile.BridgeChip, String?) {
        guard let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            throw ParseError.notJSON
        }
        guard let items = root["SPiBridgeDataType"] as? [[String: Any]] else {
            throw ParseError.missingKey("SPiBridgeDataType")
        }
        // The chip name is in ibridge_model_name. Older releases used other
        // keys, so also look at each string value for the chip name.
        var names: [String] = []
        for item in items {
            if let name = item["ibridge_model_name"] as? String { names.append(name) }
        }
        for item in items {
            for (_, value) in item {
                if let text = value as? String, !names.contains(text),
                   MacClassifier.bridge(fromName: text) == .t2 || MacClassifier.bridge(fromName: text) == .t1 {
                    names.append(text)
                }
            }
        }
        guard let name = names.first(where: { MacClassifier.bridge(fromName: $0) == .t2 })
                ?? names.first(where: { MacClassifier.bridge(fromName: $0) == .t1 })
                ?? names.first else {
            return (.none, nil)
        }
        return (MacClassifier.bridge(fromName: name), name)
    }

    // ── system_profiler SPAirPortDataType -json ────────────────────────────

    public static func wifi(systemProfilerJSON data: Data) throws -> MacProfile.Wifi? {
        guard let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            throw ParseError.notJSON
        }
        guard let items = root["SPAirPortDataType"] as? [[String: Any]] else {
            throw ParseError.missingKey("SPAirPortDataType")
        }
        for item in items {
            let interfaces = item["spairport_airport_interfaces"] as? [[String: Any]] ?? []
            for interface in interfaces {
                guard let card = interface["spairport_wireless_card_type"] as? String else { continue }
                return MacProfile.Wifi(
                    cardType: card,
                    firmware: interface["spairport_wireless_firmware_version"] as? String,
                    interface: interface["_name"] as? String,
                    vendor: card.uppercased().contains("0X14E4") ? "broadcom" : "other")
            }
        }
        return nil
    }

    // ── diskutil info -plist / ─────────────────────────────────────────────

    public static func diskInfo(plist data: Data) throws -> MacProfile.Disk {
        let dict = try plistDictionary(data)
        let stores = (dict["APFSPhysicalStores"] as? [[String: Any]] ?? [])
            .compactMap { $0["APFSPhysicalStore"] as? String }
        return MacProfile.Disk(
            filesystem: dict["FilesystemType"] as? String,
            fusion: dict["Fusion"] as? Bool,
            internal: dict["Internal"] as? Bool,
            solidState: dict["SolidState"] as? Bool,
            containerReference: dict["APFSContainerReference"] as? String,
            physicalStores: stores,
            containerSize: int64(dict["APFSContainerSize"]),
            containerFree: int64(dict["APFSContainerFree"]) ?? int64(dict["FreeSpace"]))
    }

    // ── diskutil apfs resizeContainer <c> limits -plist ────────────────────

    public static func resizeLimits(plist data: Data) throws -> MacProfile.ResizeLimits {
        let dict = try plistDictionary(data)
        guard let current = int64(dict["CurrentSize"]) else { throw ParseError.missingKey("CurrentSize") }
        // diskutil reports MinimumSizeNoGuard (the hard floor) and
        // MinimumSizePreferred (with its own margin). Some releases call the
        // floor MinimumSize.
        guard let minimum = int64(dict["MinimumSizeNoGuard"]) ?? int64(dict["MinimumSize"]) else {
            throw ParseError.missingKey("MinimumSizeNoGuard")
        }
        return MacProfile.ResizeLimits(
            currentSize: current,
            minimumSize: minimum,
            preferredMinimumSize: int64(dict["MinimumSizePreferred"]),
            maximumSize: int64(dict["MaximumSize"]))
    }

    // ── fdesetup status, csrutil status, tmutil listlocalsnapshots / ──────

    /// "FileVault is On." gives true. "FileVault is Off." gives false.
    public static func fileVault(fdesetupStatus text: String) -> Bool? {
        let lower = text.lowercased()
        if lower.contains("filevault is on") { return true }
        if lower.contains("filevault is off") { return false }
        return nil
    }

    public static func sip(csrutilStatus text: String) -> MacProfile.SIPState {
        let lower = text.lowercased()
        guard let line = lower.split(separator: "\n").first(where: { $0.contains("system integrity protection status") })
        else { return .unknown }
        if line.contains("custom configuration") || lower.contains("configuration:") { return .custom }
        if line.contains("enabled") { return .enabled }
        if line.contains("disabled") { return .disabled }
        return .unknown
    }

    /// Counts the `com.apple.TimeMachine.*` lines.
    public static func localSnapshotCount(tmutilList text: String) -> Int {
        text.split(separator: "\n").filter { $0.trimmingCharacters(in: .whitespaces).hasPrefix("com.apple.TimeMachine.") }.count
    }

    // ── helpers ────────────────────────────────────────────────────────────

    static func plistDictionary(_ data: Data) throws -> [String: Any] {
        guard let object = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil),
              let dict = object as? [String: Any] else {
            throw ParseError.notPlist
        }
        return dict
    }

    static func int64(_ value: Any?) -> Int64? {
        switch value {
        case let number as NSNumber: return number.int64Value
        case let int as Int: return Int64(int)
        case let int64 as Int64: return int64
        case let text as String: return Int64(text)
        default: return nil
        }
    }
}

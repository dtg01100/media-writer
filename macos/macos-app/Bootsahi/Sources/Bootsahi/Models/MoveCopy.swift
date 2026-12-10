import Foundation
import MacMoveCore

/// The words the move flow shows for each code from MacMoveCore. The core
/// returns codes only; this file is the one place that turns them into
/// sentences, so a test can check that each code has one without pinning it.
enum MoveCopy {
    /// One sentence under the title: what the app can do on this Mac.
    static func headline(_ eligibility: MoveEligibility) -> String {
        guard eligibility.isEligible else {
            return String(localized: "This Mac can't move to Linux yet. The reasons are below.")
        }
        switch eligibility.macClass.generation {
        case .intelNoT2:
            return String(localized: "This Mac can move to Linux. Its security settings stay as they are.")
        case .intelT2:
            return String(localized: "This Mac can move to Linux. It has a T2 chip, so you change one security setting in macOS Recovery.")
        case .appleSilicon:
            return String(localized: "This Mac can move to Linux. You approve Linux once in macOS Recovery with your password.")
        case .unknown:
            return String(localized: "This Mac can't move to Linux yet. The reasons are below.")
        }
    }

    /// The name of the class, for the summary line.
    static func generationName(_ macClass: MacClass) -> String {
        switch macClass.generation {
        case .intelNoT2: return String(localized: "Intel Mac")
        case .intelT2: return String(localized: "Intel Mac with T2 chip")
        case .appleSilicon:
            switch macClass.chip ?? .unknown {
            case .m1: return String(localized: "Mac with Apple M1")
            case .m2: return String(localized: "Mac with Apple M2")
            case .m3: return String(localized: "Mac with Apple M3")
            case .m4OrLater: return String(localized: "Mac with Apple M4 or later")
            case .unknown: return String(localized: "Mac with Apple silicon")
            }
        case .unknown: return String(localized: "Unknown Mac")
        }
    }

    static func refusal(_ code: MoveRefusal) -> String {
        switch code {
        case .virtualMac:
            return String(localized: "This Mac is a virtual machine. The move works only on a real Mac.")
        case .virtualUnknown:
            return String(localized: "The app can't tell if this Mac is a virtual machine.")
        case .generationUnknown:
            return String(localized: "The app can't tell which kind of Mac this is.")
        case .chipNotYet:
            return String(localized: "Linux on the M3 chip is not ready yet.")
        case .chipUnsupported:
            return String(localized: "Linux does not support this chip yet.")
        case .macOSTooOld:
            return String(localized: "Update macOS to version 13.5 or later first.")
        case .bootDiskNotAPFS:
            return String(localized: "The start-up disk does not use APFS.")
        case .fusionDrive:
            return String(localized: "This Mac has a Fusion Drive. The move does not support it.")
        case .externalBootDisk:
            return String(localized: "This Mac starts from an external disk. Start it from its internal disk first.")
        case .bootDiskUnknown:
            return String(localized: "The app can't read the start-up disk.")
        }
    }

    /// Notes that are a step the person does. They come together in one
    /// walkthrough (macos/docs/MIGRATION.md, "The flow, screen by screen").
    static func step(_ code: MoveNote) -> String? {
        switch code {
        case .recoveryApproval:
            return String(localized: "Start the Mac in macOS Recovery and approve Linux with your password.")
        case .t2SecurityStep:
            return String(localized: "In macOS Recovery, open Startup Security Utility and choose No Security.")
        case .intelDefaultBoot:
            return String(localized: "If Linux does not start by itself, hold the Option key when the Mac starts and choose Linux.")
        default:
            return nil
        }
    }

    /// Notes that change what the person can expect.
    static func note(_ code: MoveNote) -> String? {
        switch code {
        case .broadcomWifi:
            return String(localized: "Wi-Fi on this Mac can need an extra driver in Linux. Keep a network cable or a USB network adapter near.")
        case .fileVaultOn:
            return String(localized: "FileVault is on, so Linux also gets disk encryption. Your files wait in a box without encryption until Linux copies them, and then Linux erases the box.")
        case .localSnapshots:
            return String(localized: "Time Machine keeps local snapshots on this Mac. The app removes old ones to make room, after you agree.")
        case .virtualDriveMode:
            return String(localized: "Test mode: this virtual Mac is accepted for automated tests only.")
        default:
            return nil
        }
    }
}

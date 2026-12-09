// SPDX-License-Identifier: Apache-2.0
// Copyright TunaOS contributors.
//
// Copied from tuna-os/iso-builder desktop/macos/Sources/MediaWriterCore/Strings.swift
// (b7774cf) under the Apache License, Version 2.0 (see LICENSE-APACHE-2.0 at
// the root of this Swift package). Modified in Bootsahi: cell strings.
// Distributed as part of Bootsahi (Bluefin Media Writer for macOS, GPL-3.0).

import Foundation

/// Every user-visible string, in one place. Each goes through
/// `String(localized:)`, so a `Localizable.strings` table in the app bundle
/// translates it with no code change. The app name is a brand and stays as
/// is. Keep the main path free of jargon (no "OCI", "bootc", "EROFS", "ISO"
/// only where the user explicitly asked for a file).
public enum Strings {
    public static let appName = "Bluefin Media Writer"

    // Step titles (sidebar/header)
    public static let stepChoose = String(localized: "Choose")
    public static let stepDestination = String(localized: "USB stick")
    public static let stepProgress = String(localized: "Create")
    public static let stepDone = String(localized: "Done")

    // 1. Choose
    public static let chooseTitle = String(localized: "Choose your Bluefin")
    public static let chooseSubtitle = String(localized: "Pick a desktop. You can change the base system below.")
    public static let baseLabel = String(localized: "Base system")
    public static let moreOptions = String(localized: "More options")
    public static let computerTypeLabel = String(localized: "Computer type")
    public static let continueButton = String(localized: "Continue")
    public static let openRequestButton = String(localized: "Open Build Request…")
    public static let openRequestMessage = String(localized: "Choose a build request exported from projectbluefin.io.")
    public static let loadingCatalog = String(localized: "Loading the list of available systems…")
    public static let catalogFailedTitle = String(localized: "Couldn't load the list of systems")
    public static let retryButton = String(localized: "Try Again")
    public static let requestUnreadable = String(localized: "That file is not a Bluefin build request.")
    public static let fromRequestLabel = String(localized: "From build request")

    // Links from projectbluefin.io (--target / bluefin-media-writer://build?target=)
    public static let linkErrorTitle = String(localized: "Couldn't open that link")
    public static let linkInvalid = String(localized: "That link could not be read.")
    public static let linkUnknownTarget = String(localized: "The system in that link is not available.")
    public static let linkBusy = String(localized: "Finish or cancel the current job, then open the link again.")
    public static let linkBusyInstall = String(localized: "Finish installing Bluefin on this Mac first, then open the link again.")

    // Prepared installer cells (…&cell=REF&digest=sha256:… links)
    public static func cellImage(_ reference: String) -> String {
        String(localized: "Installer image: \(reference)")
    }
    public static let cellDigestChanged = String(localized: "The installer image changed since the link was made. Ask for a fresh link and try again.")

    public static func platformLabel(_ platform: String) -> String {
        switch platform {
        case "linux/amd64", "linux/amd64/v2": return String(localized: "Intel or AMD PC")
        case "linux/arm64": return String(localized: "ARM PC")
        default: return platform
        }
    }

    // 2. Destination
    public static let destinationTitle = String(localized: "Choose a USB stick")
    public static let destinationSubtitle = String(localized: "Plug in a USB stick of 8 GB or more. It will be erased.")
    public static let noDrives = String(localized: "No USB stick found. Plug one in — it shows up here automatically.")
    public static let writeButton = String(localized: "Write to USB Stick")
    public static let saveISOButton = String(localized: "Save as ISO File…")
    public static let backButton = String(localized: "Back")
    public static let savePanelMessage = String(localized: "Choose where to save the ISO file.")
    public static let eraseButton = String(localized: "Erase and Write")
    public static let cancelButton = String(localized: "Cancel")

    public static func eraseTitle(name: String, size: String) -> String {
        String(localized: "Erase \(name) (\(size))?")
    }
    public static let eraseMessage = String(localized: "Everything on it is deleted, and you can't get it back.")

    // 3. Progress
    public static let progressTitleUSB = String(localized: "Creating your USB stick")
    public static let progressTitleISO = String(localized: "Creating your ISO file")
    public static let phasePreparing = String(localized: "Getting ready")
    public static let phaseDownloading = String(localized: "Downloading")
    public static let phaseBuilding = String(localized: "Building")
    public static let phaseWaitingForPermission = String(localized: "Waiting for your password")
    public static let phaseWriting = String(localized: "Writing")
    public static let phaseVerifying = String(localized: "Verifying")
    public static let permissionHint = String(localized: "macOS asks for your password so the app can write to the USB stick.")
    public static let keepPluggedIn = String(localized: "Keep the USB stick plugged in and your Mac awake.")
    public static let elevationPrompt = String(localized: "Bluefin Media Writer needs your password to write to the USB stick.")

    public static func bytesProgress(current: String, total: String) -> String {
        String(localized: "\(current) of \(total)")
    }

    // 4. Done
    // "Start … from" rather than "boot": plain words for a first-time user.
    public static let doneTitleUSB = String(localized: "Your USB stick is ready")
    public static let doneMessageUSB = String(localized: "Restart your computer and start it from the USB stick.")
    public static let doneTitleISO = String(localized: "Your ISO file is saved")
    public static let doneMessageISO = String(localized: "Write it to a USB stick, then restart your computer and start it from the USB stick.")
    public static let showInFinder = String(localized: "Show in Finder")
    public static let installDocsLink = String(localized: "How to install Bluefin")
    public static let installDocsURL = URL(string: "https://projectbluefin.io/docs")!
    public static let startOver = String(localized: "Make Another")
    public static let quitButton = String(localized: "Quit")

    public static let failedTitle = String(localized: "That didn't work")
    public static let tryAgain = String(localized: "Try Again")
    public static let showDetails = String(localized: "Show Details")
    public static let hideDetails = String(localized: "Hide Details")
    public static let noDetails = String(localized: "No details were recorded.")

    public static let cancelledNotice = String(localized: "Cancelled. If writing had already started, write the USB stick again before using it.")

    // Errors synthesised by the app (the helper provides its own messages)
    public static let helperCouldNotStart = String(localized: "The app is damaged: its build engine could not be started. Download it again.")
    public static let helperStoppedUnexpectedly = String(localized: "The build engine stopped unexpectedly.")
    public static let helperTooOld = String(localized: "This copy of the app is incomplete or out of date. Download it again.")
    public static let permissionFailed = String(localized: "macOS did not give permission to write to the USB stick.")
}

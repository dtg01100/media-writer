// SPDX-License-Identifier: Apache-2.0
// Copyright TunaOS contributors.
//
// Adapted from tuna-os/iso-builder desktop/macos/Sources/TunaOSMediaWriter/Views.swift
// (b7774cf) under the Apache License, Version 2.0 (see LICENSE-APACHE-2.0 at
// the root of this Swift package). Modified in Bootsahi: every step is a
// `WizardPage`, Back on step 1 returns to the mode chooser, cell links show
// their installer image and cannot be saved as an ISO, and the UI-smoke hooks
// are gone. Distributed as part of Bootsahi (Bluefin Media Writer for macOS,
// GPL-3.0).

import AppKit
import MediaWriterCore
import SwiftUI
import UniformTypeIdentifiers

// The "Write a USB installer" mode: Choose → USB stick → Create → Done. All
// state lives in MediaWriterCore's `FlowState`; these views only render it and
// send `FlowAction`s. The bundled `tunaos-media-helper` does the work
// (helper/PROTOCOL.md).

struct WriteRootView: View {
    @EnvironmentObject private var writer: FlowController

    var body: some View {
        Group {
            switch writer.state.step {
            case .choose: WriteChooseView()
            case .destination: WriteDestinationView()
            case .progress: WriteProgressView()
            case .done: WriteDoneView()
            }
        }
        .animation(.easeInOut(duration: 0.18), value: writer.state.step)
        // Loads the helper's catalog the first time the mode is opened; a
        // link that arrived first is opened once it has loaded.
        .onAppear { writer.start() }
        .alert(Strings.linkErrorTitle, isPresented: Binding(
            get: { writer.state.linkError != nil },
            set: { if !$0 { writer.send(.dismissLinkError) } })
        ) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(writer.state.linkError ?? "")
        }
    }
}

// MARK: - 1. Choose

private struct WriteChooseView: View {
    @EnvironmentObject private var app: AppModeModel
    @EnvironmentObject private var writer: FlowController
    @State private var importing = false
    @State private var importError: String?
    @State private var showCatalogDetails = false

    private var state: FlowState { writer.state }

    var body: some View {
        WizardPage(
            symbol: "externaldrive.badge.plus",
            title: Strings.chooseTitle,
            subtitle: Strings.chooseSubtitle
        ) {
            if state.catalog == nil {
                catalogPlaceholder
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 20) {
                        desktopGrid
                        options
                    }
                    .padding(.vertical, 4)
                }
            }
        } actions: {
            Button(Strings.backButton) { app.leaveWrite(writer: writer) }
                .secondaryAction()
            Button(Strings.openRequestButton) { importing = true }
                .secondaryAction()
                .disabled(state.catalog == nil && state.catalogError == nil)
            Button(Strings.continueButton) { writer.send(.continueToDestination) }
                .primaryAction()
                .disabled(state.source == nil)
        }
        .fileImporter(isPresented: $importing, allowedContentTypes: [.json]) { result in
            do {
                writer.send(.openRequest(try BuildRequestFile.load(try result.get())))
            } catch let failure as HelperFailure {
                importError = failure.message
            } catch {
                importError = error.localizedDescription
            }
        }
        .alert(Strings.requestUnreadable, isPresented: Binding(
            get: { importError != nil }, set: { if !$0 { importError = nil } })
        ) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(importError ?? "")
        }
    }

    @ViewBuilder private var catalogPlaceholder: some View {
        VStack(spacing: Metrics.sectionSpacing) {
            Spacer()
            if let failure = state.catalogError {
                Image(systemName: "wifi.exclamationmark")
                    .font(.system(size: 40))
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
                Text(Strings.catalogFailedTitle).font(.title2.weight(.semibold))
                Text(failure.message)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .textSelection(.enabled)
                Button(Strings.retryButton) { writer.send(.reloadCatalog) }
                    .buttonStyle(.borderedProminent)
                WriteDetailsDisclosure(isExpanded: $showCatalogDetails, text: failure.details)
                    .frame(maxWidth: 520)
            } else {
                ProgressView()
                Text(Strings.loadingCatalog).foregroundStyle(.secondary)
            }
            Spacer()
        }
        .frame(maxWidth: .infinity)
    }

    private var desktopGrid: some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 220), spacing: Metrics.sectionSpacing)],
                  spacing: Metrics.sectionSpacing) {
            ForEach(state.availableDesktops) { desktop in
                WriteDesktopCard(desktop: desktop, selected: desktop.id == state.desktopID) {
                    writer.send(.selectDesktop(desktop.id))
                }
            }
        }
    }

    @ViewBuilder private var options: some View {
        Form {
            Picker(Strings.baseLabel, selection: Binding(
                get: { state.baseID ?? "" },
                set: { writer.send(.selectBase($0)) })
            ) {
                ForEach(state.availableBases) { base in
                    Text(base.label).tag(base.id)
                }
            }
            .pickerStyle(.menu)
            .frame(maxWidth: 460)

            if state.availablePlatforms.count > 1 {
                DisclosureGroup(Strings.moreOptions) {
                    Picker(Strings.computerTypeLabel, selection: Binding(
                        get: { state.platform },
                        set: { writer.send(.selectPlatform($0)) })
                    ) {
                        ForEach(state.availablePlatforms, id: \.self) { platform in
                            Text(Strings.platformLabel(platform)).tag(platform)
                        }
                    }
                    .pickerStyle(.radioGroup)
                    .padding(.top, 6)
                }
                .frame(maxWidth: 460, alignment: .leading)
            }
        }
    }
}

private struct WriteDesktopCard: View {
    // Qualified: Bootsahi's own `Catalog` is the Mac install catalog.
    let desktop: MediaWriterCore.Catalog.Desktop
    let selected: Bool
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: Metrics.rowSpacing) {
                HStack {
                    Text(desktop.label).font(.headline)
                    Spacer()
                    Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                        .foregroundStyle(selected ? Color.accentColor : Color.secondary)
                        .font(.title3)
                        .accessibilityHidden(true)
                }
                Text(desktop.description ?? "")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(3)
                    .multilineTextAlignment(.leading)
                    .frame(maxWidth: .infinity, minHeight: 44, alignment: .topLeading)
            }
            .padding(Metrics.sectionSpacing)
            .background(
                RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                    .fill(selected ? Color.accentColor.opacity(0.10) : Color(nsColor: .controlBackgroundColor)))
            .overlay(
                RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                    .strokeBorder(selected ? Color.accentColor : Color(nsColor: .separatorColor),
                                  lineWidth: selected ? 2 : 1))
            .contentShape(RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous))
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

// MARK: - 2. Destination

private struct WriteDestinationView: View {
    @EnvironmentObject private var writer: FlowController

    private var state: FlowState { writer.state }

    private var sourceSummary: String {
        switch state.source {
        case .request(_, let summary, _)?:
            return "\(Strings.fromRequestLabel): \(summary)"
        case .target(let target)?, .cell(let target, _, _)?:
            let desktop = state.catalog?.desktops.first { $0.id == target.desktop }?.label ?? target.desktop
            let base = state.catalog?.bases.first { $0.id == target.base }?.label ?? target.base
            return "Bluefin \(desktop) · based on \(base) · \(Strings.platformLabel(target.platform))"
        case nil:
            return ""
        }
    }

    /// The prepared image a cell link names: its pinned manifest when the
    /// link has one, else the reference.
    private var cellImage: String? {
        guard case .cell(_, let ref, let digest)? = state.source else { return nil }
        return Strings.cellImage(digest.isEmpty ? ref : digest)
    }

    var body: some View {
        WizardPage(
            symbol: "externaldrive",
            title: Strings.destinationTitle,
            subtitle: Strings.destinationSubtitle
        ) {
            VStack(alignment: .leading, spacing: Metrics.itemSpacing) {
                Label(sourceSummary, systemImage: "shippingbox")
                    .foregroundStyle(.secondary)
                if let cellImage {
                    Text(cellImage)
                        .font(.caption.monospaced())
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                        .lineLimit(2)
                        .truncationMode(.middle)
                }
                if let notice = state.notice {
                    Label(notice, systemImage: "info.circle")
                        .foregroundStyle(.orange)
                        .fixedSize(horizontal: false, vertical: true)
                }
                driveList
                if let error = state.drivesError {
                    // A symbol as well as red: colour alone does not carry
                    // meaning for everyone.
                    Label {
                        Text(error)
                    } icon: {
                        Image(systemName: "exclamationmark.triangle.fill")
                    }
                    .font(.callout)
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
        } actions: {
            Button(Strings.backButton) { writer.send(.back) }
                .secondaryAction()
            if state.source?.isCell == false {
                Button(Strings.saveISOButton, action: saveISO)
                    .secondaryAction()
            }
            Button(Strings.writeButton) { writer.send(.requestErase) }
                .primaryAction()
                .disabled(state.selectedDrive == nil)
        }
        .confirmationDialog(
            eraseTitle,
            isPresented: Binding(
                get: { writer.state.pendingErase != nil },
                set: { if !$0 { writer.send(.dismissErase) } }),
            titleVisibility: .visible
        ) {
            Button(Strings.eraseButton, role: .destructive) { writer.send(.confirmErase) }
            Button(Strings.cancelButton, role: .cancel) { writer.send(.dismissErase) }
        } message: {
            Text(Strings.eraseMessage)
        }
    }

    private var eraseTitle: String {
        guard let drive = state.pendingErase else { return "" }
        return Strings.eraseTitle(name: drive.name, size: Format.bytes(drive.sizeBytes))
    }

    @ViewBuilder private var driveList: some View {
        if state.drives.isEmpty {
            HStack(spacing: Metrics.itemSpacing) {
                ProgressView().controlSize(.small)
                Text(Strings.noDrives).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, minHeight: 180)
            .background(
                RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                    .fill(Color(nsColor: .controlBackgroundColor)))
        } else {
            List(state.drives, selection: Binding(
                get: { writer.state.selectedDriveID },
                set: { writer.send(.selectDrive($0)) })
            ) { drive in
                HStack(spacing: Metrics.itemSpacing) {
                    Image(systemName: drive.bus == "sd" ? "sdcard.fill" : "externaldrive.fill")
                        .font(.title2)
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(drive.name).font(.headline)
                        Text(Format.bytes(drive.sizeBytes)).font(.callout).foregroundStyle(.secondary)
                    }
                }
                .padding(.vertical, 4)
                .tag(drive.id)
            }
            .listStyle(.bordered(alternatesRowBackgrounds: false))
            .frame(minHeight: 180)
        }
    }

    private func saveISO() {
        let panel = NSSavePanel()
        panel.message = Strings.savePanelMessage
        panel.nameFieldStringValue = state.defaultISOFilename
        panel.allowedContentTypes = [UTType(filenameExtension: "iso") ?? .diskImage]
        panel.canCreateDirectories = true
        let handle: (NSApplication.ModalResponse) -> Void = { response in
            if response == .OK, let url = panel.url {
                writer.send(.saveISO(url))
            }
        }
        if let window = NSApp.keyWindow {
            panel.beginSheetModal(for: window, completionHandler: handle)
        } else {
            handle(panel.runModal())
        }
    }
}

// MARK: - 3. Progress

private struct WriteProgressView: View {
    @EnvironmentObject private var writer: FlowController

    private var state: FlowState { writer.state }

    var body: some View {
        WizardPage(
            symbol: "arrow.down.circle",
            title: state.job?.writesDrive == false ? Strings.progressTitleISO : Strings.progressTitleUSB
        ) {
            VStack(alignment: .leading, spacing: Metrics.sectionSpacing) {
                Spacer()
                Text(state.stage.label).font(.title2.weight(.medium))
                if let fraction = state.fraction, state.stage != .waitingForPermission {
                    ProgressView(value: fraction)
                        .progressViewStyle(.linear)
                } else {
                    ProgressView()
                        .progressViewStyle(.linear)
                }
                HStack {
                    if let done = state.bytesDone, let total = state.bytesTotal, total > 0 {
                        Text(Strings.bytesProgress(current: Format.bytes(done), total: Format.bytes(total)))
                    }
                    Spacer()
                    if let fraction = state.fraction, state.stage != .waitingForPermission {
                        Text(fraction.formatted(.percent.precision(.fractionLength(0))))
                    }
                }
                .font(.callout.monospacedDigit())
                .foregroundStyle(.secondary)
                if state.stage == .waitingForPermission {
                    Label(Strings.permissionHint, systemImage: "lock")
                        .foregroundStyle(.secondary)
                } else if state.job?.writesDrive == true {
                    Label(Strings.keepPluggedIn, systemImage: "bolt.horizontal")
                        .foregroundStyle(.secondary)
                }
                Spacer()
            }
        } actions: {
            Button(Strings.cancelButton) { writer.cancel() }
                .secondaryAction()
                .keyboardShortcut(.cancelAction)
        }
    }
}

// MARK: - 4. Done

private struct WriteDoneView: View {
    @EnvironmentObject private var writer: FlowController
    @State private var showDetails = false

    var body: some View {
        WizardPage(symbol: symbol, title: title) {
            VStack(alignment: .leading, spacing: Metrics.sectionSpacing) {
                switch writer.state.outcome {
                case .wroteDrive?:
                    Text(Strings.doneMessageUSB)
                    Link(Strings.installDocsLink, destination: Strings.installDocsURL)
                case .savedISO(let url)?:
                    Text(url.lastPathComponent)
                        .font(.callout.monospaced())
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                    Text(Strings.doneMessageISO)
                    HStack(spacing: 16) {
                        Button(Strings.showInFinder) { NSWorkspace.shared.activateFileViewerSelecting([url]) }
                        Link(Strings.installDocsLink, destination: Strings.installDocsURL)
                    }
                case .failed(let message)?:
                    Text(message)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .frame(maxWidth: 520, alignment: .leading)
                    WriteDetailsDisclosure(isExpanded: $showDetails, text: writer.state.log)
                        .frame(maxWidth: 560)
                case nil:
                    EmptyView()
                }
            }
        } actions: {
            Button(Strings.startOver) {
                showDetails = false
                writer.send(.startOver)
            }
            .secondaryAction()
            if case .failed? = writer.state.outcome {
                Button(Strings.tryAgain) {
                    showDetails = false
                    writer.send(.tryAgain)
                }
                .primaryAction()
            } else {
                Button(Strings.quitButton) { NSApp.terminate(nil) }
                    .primaryAction()
            }
        }
    }

    private var symbol: String {
        if case .failed? = writer.state.outcome { return "exclamationmark.triangle.fill" }
        return "checkmark.circle.fill"
    }

    private var title: String {
        switch writer.state.outcome {
        case .wroteDrive?: return Strings.doneTitleUSB
        case .savedISO?: return Strings.doneTitleISO
        case .failed?: return Strings.failedTitle
        case nil: return ""
        }
    }
}

private struct WriteDetailsDisclosure: View {
    @Binding var isExpanded: Bool
    let text: String

    var body: some View {
        VStack(alignment: .leading, spacing: Metrics.rowSpacing) {
            Button(isExpanded ? Strings.hideDetails : Strings.showDetails) { isExpanded.toggle() }
                .buttonStyle(.link)
            if isExpanded {
                ScrollView {
                    Text(text.isEmpty ? Strings.noDetails : text)
                        .font(.caption.monospaced())
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(8)
                }
                .frame(height: 150)
                .background(RoundedRectangle(cornerRadius: 6).fill(Color(nsColor: .textBackgroundColor)))
                .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color(nsColor: .separatorColor)))
            }
        }
    }
}

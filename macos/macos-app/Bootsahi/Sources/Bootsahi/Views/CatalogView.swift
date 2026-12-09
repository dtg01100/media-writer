import SwiftUI

struct CatalogView: View {
    @EnvironmentObject var flow: InstallFlowViewModel
    @State private var showDetails = false

    var body: some View {
        /// Only offer entries that have passed the Asahi golden-manifest
        /// harness (tuna-os/tunaOS#910). An unverified image may leave a Mac
        /// unbootable after the recoveryOS blessing step — the single worst
        /// outcome this project can produce (#41). An entry must also name a
        /// signer the app trusts at compile time; the bootstrap agent refuses
        /// any other at first boot, after the disk is repartitioned (#193).
        /// The organization's AllowedImages policy narrows the list further.
        let verified = flow.offeredEntries

        return WizardPage(
            symbol: "shippingbox",
            title: "Choose what to install",
            subtitle: "Every option passed a full install test on Apple Silicon Macs. You can switch to a different one later without reinstalling."
        ) {
            VStack(alignment: .leading, spacing: Metrics.sectionSpacing) {
                if !verified.isEmpty {
                    list(verified)
                    if let entry = flow.selectedEntry {
                        details(for: entry)
                    }
                } else {
                    emptyState
                }
            }
        } actions: {
            Button("Continue") { flow.advanceToOptions() }
                .primaryAction()
                .disabled(flow.selectedEntry == nil)
        }
    }

    private func list(_ entries: [CatalogEntry]) -> some View {
        // A selectable List is the macOS idiom here: it brings keyboard
        // navigation, the correct selection highlight in both appearances, and
        // focus-ring behaviour that a stack of custom tappable rows would each
        // have to reimplement, badly.
        List(entries, selection: $flow.selectedEntry) { entry in
            HStack(alignment: .top, spacing: Metrics.itemSpacing) {
                Image(systemName: "cube.transparent")
                    .font(.title2)
                    .symbolRenderingMode(.hierarchical)
                    .foregroundStyle(.tint)
                    .frame(width: 26)
                    .accessibilityHidden(true)

                VStack(alignment: .leading, spacing: 4) {
                    // Desktop first for Bluefin, the product name for any
                    // other (catalog/README.md "Display names").
                    HStack(spacing: 6) {
                        Text(entry.title)
                            .font(.headline)
                        StreamBadge(stream: entry.stream)
                    }
                    Text(entry.subtitle)
                        .font(.subheadline)
                        .foregroundStyle(.secondary)
                    Text(entry.description)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    if let codeName = entry.codeNameDetail {
                        Text(codeName)
                            .font(.caption)
                            .foregroundStyle(.tertiary)
                    }
                }
            }
            .padding(.vertical, 4)
            .tag(entry as CatalogEntry?)
        }
        .listStyle(.inset)
        .scrollContentBackground(.hidden)
        .background(
            RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                .fill(Color(nsColor: .textBackgroundColor)))
        .overlay(
            RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                .strokeBorder(Color(nsColor: .separatorColor)))
    }

    /// The image reference is what actually gets installed, and it is what a
    /// user pastes into a bug report. It means nothing to someone choosing a
    /// desktop, so it sits one click away, in the font that signals "copy this
    /// verbatim".
    private func details(for entry: CatalogEntry) -> some View {
        DisclosureGroup("Details", isExpanded: $showDetails) {
            LabeledContent("Image") {
                Text(entry.imgref)
                    .font(.caption.monospaced())
                    .textSelection(.enabled)
            }
            .padding(.top, 4)
        }
        .font(.callout)
    }

    @ViewBuilder
    private var emptyState: some View {
        // Empty while verified images exist: the organization's policy removed them all.
        let filteredByPolicy = (flow.catalog?.entries ?? []).contains { $0.isOfferable }
        let message = filteredByPolicy
            ? ManagedPolicy.noAllowedImages
            : String(localized: "No tested systems are available right now. This app offers a system only after it passes a full install test on Apple Silicon Macs. An untested system can stop your Mac from starting up.")
        if #available(macOS 14.0, *) {
            ContentUnavailableView {
                Label("No systems available", systemImage: "shippingbox")
            } description: {
                Text(message)
            }
        } else {
            VStack(spacing: Metrics.rowSpacing) {
                Image(systemName: "shippingbox")
                    .font(.system(size: 32))
                    .accessibilityHidden(true)
                    .symbolRenderingMode(.hierarchical)
                    .foregroundStyle(.secondary)
                Text("No systems available").font(.headline)
                Text(message)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}

/// Release stream, as a quiet capsule rather than parenthesised text.
///
/// It then reads as metadata instead of as part of the name, and colour carries
/// the one thing that matters at a glance: whether this build is meant to be
/// stable.
private struct StreamBadge: View {
    let stream: String

    var body: some View {
        Text(stream)
            .font(.caption2.weight(.medium))
            .padding(.horizontal, 6)
            .padding(.vertical, 2)
            .background(tint.opacity(0.15), in: Capsule())
            .foregroundStyle(tint)
            .accessibilityLabel(Text("\(stream) release"))
    }

    private var tint: Color {
        switch stream.lowercased() {
        case "stable": return .green
        case "testing", "beta": return .orange
        default: return .secondary
        }
    }
}

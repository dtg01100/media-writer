import SwiftUI

/// The screen after the welcome: install Bluefin on this Mac (the Bootsahi
/// flow), or write a USB installer.
///
/// The install choice carries the hardware gate that used to sit on the
/// welcome screen, unchanged: an unlisted model gets the gate's refusal text
/// and cannot choose it; a listed model must acknowledge its caution first.
/// The organization's policy (ManagedPolicy) can turn off either choice; its
/// text then replaces the gate's.
struct ModeChooserView: View {
    @EnvironmentObject var app: AppModeModel
    @EnvironmentObject var flow: InstallFlowViewModel

    enum Choice {
        case install
        case write
    }

    private let hardware: HardwareGate.Status
    @State private var choice: Choice?
    /// The user's acknowledgement of this model's caution text. The install
    /// choice stays disabled until it is set, and is never enabled on an
    /// unlisted model.
    @State private var cautionAcknowledged = false

    init(hardware: HardwareGate.Status = HardwareGate.current()) {
        self.hardware = hardware
    }

    private var installChoice: AppModeModel.Choice { app.installChoice(hardware: hardware) }

    private var canContinue: Bool {
        switch choice {
        case .install?:
            return installChoice == .available
                && HardwareGate.canContinue(hardware, acknowledged: cautionAcknowledged)
        case .write?: return app.writeChoice == .available
        case nil: return false
        }
    }

    var body: some View {
        WizardPage(
            symbol: "square.split.2x1",
            title: "What would you like to do?",
            subtitle: "You can come back here and choose the other one later."
        ) {
            VStack(alignment: .leading, spacing: Metrics.sectionSpacing) {
                ModeCard(
                    symbol: "laptopcomputer",
                    title: "Install Bluefin on this Mac",
                    detail: "Shares this disk with macOS. A small starter system goes on the disk now. The desktop you pick downloads the first time it starts, so keep your Wi-Fi details handy.",
                    selected: choice == .install,
                    action: { choice = .install }
                )
                .disabled(installChoice != .available)

                if installChoice == .turnedOff {
                    TurnedOffNotice()
                } else {
                    hardwareNotice
                }

                ModeCard(
                    symbol: "externaldrive",
                    title: "Write a USB installer",
                    detail: "Erases a USB stick of 8 GB or more and writes the Bluefin installer to it, for a PC.",
                    selected: choice == .write,
                    action: { choice = .write }
                )
                .disabled(app.writeChoice != .available)

                if app.writeChoice == .turnedOff {
                    TurnedOffNotice()
                }

                if app.policy.isManaged {
                    ManagedNote()
                }
            }
            .frame(maxWidth: 560, alignment: .leading)
        } actions: {
            Button("Back") { app.backToWelcome() }
                .secondaryAction()
            Button("Continue", action: proceed)
                .primaryAction()
                .disabled(!canContinue)
        }
    }

    /// The gate's own text: the refusal for an unlisted model, or the
    /// listed model's caution and its acknowledgement.
    @ViewBuilder private var hardwareNotice: some View {
        switch hardware {
        case .unsupported(_, let reason):
            // The reason alone: a model identifier such as "Mac15,3" means
            // nothing to the person reading it. The pointer to the USB
            // installer is added only when the policy leaves that choice on.
            Label {
                if app.writeChoice == .available {
                    Text(verbatim: reason + " ") + Text("You can still write a USB installer.")
                } else {
                    Text(verbatim: reason)
                }
            } icon: {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange)
            }
            .font(.callout)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityElement(children: .combine)
        case .supported(let entry):
            VStack(alignment: .leading, spacing: Metrics.rowSpacing) {
                Label {
                    Text(verbatim: "\(entry.name): \(entry.caution)")
                } icon: {
                    Image(systemName: "exclamationmark.triangle")
                        .foregroundStyle(.orange)
                }
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                Toggle("I have read this and want to continue", isOn: $cautionAcknowledged)
            }
            .padding(.leading, 12)
            .accessibilityElement(children: .contain)
        }
    }

    private func proceed() {
        switch choice {
        case .install?:
            guard app.chooseInstall(gate: hardware, acknowledged: cautionAcknowledged) else { return }
            if let url = AppResources.url(forResource: "catalog", withExtension: "json") {
                flow.loadCatalog(from: url)
            }
            flow.advanceToCatalog()
        case .write?:
            app.chooseWrite()
        case nil:
            break
        }
    }
}

/// The organization's text under a mode its policy turns off.
private struct TurnedOffNotice: View {
    var body: some View {
        Label {
            Text(ManagedPolicy.turnedOffText)
        } icon: {
            Image(systemName: "lock.fill")
                .foregroundStyle(.secondary)
        }
        .font(.callout)
        .foregroundStyle(.secondary)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityElement(children: .combine)
    }
}

/// One selectable mode: a large, plain button that shows its selection the
/// way the catalog's list does.
private struct ModeCard: View {
    let symbol: String
    let title: LocalizedStringKey
    let detail: LocalizedStringKey
    let selected: Bool
    let action: () -> Void

    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        Button(action: action) {
            HStack(alignment: .top, spacing: Metrics.itemSpacing) {
                Image(systemName: symbol)
                    .font(.title)
                    .symbolRenderingMode(.hierarchical)
                    .foregroundStyle(.tint)
                    .frame(width: 34)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 4) {
                    Text(title).font(.headline)
                    Text(detail)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .multilineTextAlignment(.leading)
                }
                Spacer(minLength: 0)
                Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                    .font(.title3)
                    .foregroundStyle(selected ? Color.accentColor : Color.secondary)
                    .accessibilityHidden(true)
            }
            .padding(Metrics.sectionSpacing)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(
                RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                    .fill(selected ? Color.accentColor.opacity(0.10) : Color(nsColor: .controlBackgroundColor)))
            .overlay(
                RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous)
                    .strokeBorder(selected ? Color.accentColor : Color(nsColor: .separatorColor),
                                  lineWidth: selected ? 2 : 1))
            .contentShape(RoundedRectangle(cornerRadius: Metrics.cornerRadius, style: .continuous))
            .opacity(isEnabled ? 1 : 0.5)
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

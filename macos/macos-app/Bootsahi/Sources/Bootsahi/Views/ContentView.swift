import SwiftUI

struct ContentView: View {
    @EnvironmentObject var flow: InstallFlowViewModel

    var body: some View {
        Group {
            switch flow.step {
            case .welcome:
                WelcomeView()
            case .catalog:
                CatalogView()
            case .options:
                OptionsView()
            case .diskSlider, .installing:
                InstallProgressView()
            case .recoveryWalkthrough:
                RecoveryWalkthroughView()
            case .done:
                // The recovery screen's button only moves here; it does not
                // shut the Mac down. So this screen says what to do next in
                // plain words, with no "bless" or "recoveryOS".
                TerminalView(
                    symbol: "checkmark.circle.fill",
                    tint: .green,
                    title: Text("Shut down to finish"),
                    message: Text("Choose Apple menu > Shut Down. When the Mac is off, press and hold the power button until you see \u{201C}Loading startup options\u{2026}\u{201D}, then choose Bluefin."))
            case .failed(let reason):
                // The reason is backend text for a bug report, not for the
                // user to act on. It sits one click away, selectable.
                TerminalView(
                    symbol: "xmark.circle.fill",
                    tint: .red,
                    title: Text("The installation didn't finish"),
                    message: Text("If you ask for help, open Details and copy the text in it."),
                    details: reason)
            }
        }
        // A crossfade rather than a hard cut. macOS assistants transition; a
        // full-window instant swap reads as a page load, which is a large part
        // of why this app felt like a website in a window.
        .animation(.easeInOut(duration: 0.18), value: flow.step)
        .onAppear { flow.startE2EDriveIfEnabled() }
    }
}

/// Shared end-of-flow screen for both success and failure.
///
/// They were previously two ad-hoc VStacks with different spacing, and the
/// failure one showed a bare `Text(reason)` the user could not select.
private struct TerminalView: View {
    let symbol: String
    let tint: Color
    let title: Text
    let message: Text
    let details: String?

    @State private var showDetails = false

    // Spelled out: a private stored property makes the synthesized
    // memberwise initializer private too.
    init(symbol: String, tint: Color, title: Text, message: Text, details: String? = nil) {
        self.symbol = symbol
        self.tint = tint
        self.title = title
        self.message = message
        self.details = details
    }

    var body: some View {
        VStack(spacing: Metrics.sectionSpacing) {
            Image(systemName: symbol)
                .font(.system(size: 52))
                .symbolRenderingMode(.hierarchical)
                .foregroundStyle(tint)
                .accessibilityHidden(true)

            VStack(spacing: Metrics.rowSpacing) {
                title
                    .font(.title.weight(.semibold))
                    .accessibilityAddTraits(.isHeader)

                message
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: 460)
            }
            .accessibilityElement(children: .combine)

            if let details {
                DisclosureGroup(isExpanded: $showDetails) {
                    // Always selectable: the failure reason is the one thing a
                    // user gets asked for in a bug report, and it is usually a
                    // long backend string. Copyable beats retyping it from a
                    // screenshot.
                    Text(details)
                        .font(.caption.monospaced())
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.top, Metrics.rowSpacing)
                } label: {
                    Text("Details")
                }
                .frame(maxWidth: 460)
            }
        }
        .padding(Metrics.margin * 2)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

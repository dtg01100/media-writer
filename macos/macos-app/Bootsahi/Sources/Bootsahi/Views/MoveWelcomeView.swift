import MacMoveCore
import SwiftUI

/// The first screen of "move this Mac to Linux" (macos/docs/MIGRATION.md,
/// "The flow, screen by screen", step 1). It reads only the Mac profile and
/// says, in one sentence, what the app can do on this Mac. Then it lists the
/// steps that Apple forces, all in one place, or the reasons it refuses.
///
/// Today only Drive mode shows it (`MoveLaunch`). The next screens (the
/// category list and the space slider) come in later changes.
struct MoveWelcomeView: View {
    let profile: MacProfile
    let eligibility: MoveEligibility
    var onContinue: () -> Void = {}

    var body: some View {
        WizardPage(
            symbol: eligibility.isEligible ? "arrow.right.circle" : "exclamationmark.triangle",
            title: String(localized: "Move this Mac to Linux"),
            subtitle: MoveCopy.headline(eligibility)
        ) {
            VStack(alignment: .leading, spacing: Metrics.sectionSpacing) {
                summary
                if eligibility.isEligible {
                    steps
                } else {
                    section(String(localized: "Why not"),
                            symbol: "xmark.octagon",
                            lines: eligibility.refusals.map(MoveCopy.refusal))
                }
                let notes = eligibility.notes.compactMap(MoveCopy.note)
                if !notes.isEmpty {
                    section(String(localized: "Good to know"), symbol: "info.circle", lines: notes)
                }
            }
            .frame(maxWidth: 560, alignment: .leading)
        } actions: {
            if eligibility.isEligible {
                Button(String(localized: "Continue")) { onContinue() }
                    .primaryAction()
            } else {
                Button(String(localized: "Quit")) { NSApplication.shared.terminate(nil) }
                    .secondaryAction()
            }
        }
    }

    /// "MacBook Pro (MacBookPro16,1), Intel Mac with T2 chip, macOS 15.1".
    private var summary: some View {
        Label {
            Text(verbatim: "\(MoveCopy.generationName(eligibility.macClass)) \u{2014} \(profile.hardware.model), macOS \(profile.os.productVersion)")
                .font(.callout)
                .foregroundStyle(.secondary)
        } icon: {
            Image(systemName: "desktopcomputer")
                .symbolRenderingMode(.hierarchical)
                .foregroundStyle(.tint)
        }
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    private var steps: some View {
        let lines = eligibility.notes.compactMap(MoveCopy.step)
        if !lines.isEmpty {
            VStack(alignment: .leading, spacing: Metrics.itemSpacing) {
                Text(String(localized: "Steps that Apple asks you to do"))
                    .font(.headline)
                ForEach(Array(lines.enumerated()), id: \.offset) { index, line in
                    HStack(alignment: .firstTextBaseline, spacing: Metrics.itemSpacing) {
                        Text("\(index + 1)")
                            .font(.callout.weight(.semibold).monospacedDigit())
                            .foregroundStyle(.white)
                            .frame(width: 24, height: 24)
                            .background(Circle().fill(Color.accentColor))
                            .accessibilityHidden(true)
                        Text(line)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .accessibilityElement(children: .combine)
                }
                Text(String(localized: "The app shows each step with pictures when you get there."))
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            .padding(Metrics.itemSpacing)
            .frame(maxWidth: .infinity, alignment: .leading)
            .wizardSurface()
        }
    }

    private func section(_ title: String, symbol: String, lines: [String]) -> some View {
        VStack(alignment: .leading, spacing: Metrics.rowSpacing) {
            Label(title, systemImage: symbol)
                .font(.headline)
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                Text(line)
                    .font(.callout)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// How the app starts the move flow. Drive mode only, for now: the E2E and
/// the screenshot job set `BOOTSAHI_MOVE_PROFILE` to a profile JSON file, or
/// to "live" to read this Mac.
enum MoveLaunch {
    static func writeToStandardError(_ line: String) {
        FileHandle.standardError.write(Data("bootsahi: \(line)\n".utf8))
    }

    /// Read once per launch: the live probes run commands.
    static let launched = current()

    static func current(environment: [String: String] = ProcessInfo.processInfo.environment,
                        report: (String) -> Void = MoveLaunch.writeToStandardError)
        -> (MacProfile, MoveEligibility)? {
        guard environment["BOOTSAHI_E2E_DRIVE"] == "1", let source = environment["BOOTSAHI_MOVE_PROFILE"] else {
            return nil
        }
        let profile: MacProfile
        if source == "live" {
            profile = MacProfileCollector.live().collect()
        } else {
            guard let data = FileManager.default.contents(atPath: source) else {
                report("BOOTSAHI_MOVE_PROFILE=\(source): cannot read the file; showing the install screen")
                return nil
            }
            struct Wrapped: Decodable { var profile: MacProfile }
            if let wrapped = try? JSONDecoder().decode(Wrapped.self, from: data) {
                profile = wrapped.profile
            } else {
                do {
                    profile = try MacProfile.decode(data)
                } catch {
                    report("BOOTSAHI_MOVE_PROFILE=\(source): cannot decode the profile (\(error)); showing the install screen")
                    return nil
                }
            }
        }
        return (profile, MoveEligibility.evaluate(profile, driveMode: true))
    }
}

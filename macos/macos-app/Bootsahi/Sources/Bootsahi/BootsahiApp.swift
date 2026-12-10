import AppKit
import MediaWriterCore
import SwiftUI

@main
struct BootsahiApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @StateObject private var flow: InstallFlowViewModel
    @StateObject private var app: AppModeModel
    @StateObject private var writer: FlowController
    private let options: LaunchOptions

    init() {
        // `--make-startup-disk BSDNAME MOUNTPOINT` (D5, Intel only) runs the
        // startup-disk step with no window and exits. The Intel VM E2E calls it
        // with sudo; see Backend/StartupDisk.swift.
        if let status = StartupDiskCommand.runIfRequested(CommandLine.arguments) {
            exit(status)
        }
        let options = LaunchOptions.parse(CommandLine.arguments)
        self.options = options
        // The organization's managed preferences (configuration profile).
        let policy = ManagedPolicy.read()
        _flow = StateObject(wrappedValue: InstallFlowViewModel(policy: policy))
        // Drive mode (E2EDrive) scripts the Mac install, so it starts there.
        _app = StateObject(wrappedValue: AppModeModel(screen: E2EDrive.isEnabled ? .install : .welcome,
                                                      policy: policy))
        _writer = StateObject(wrappedValue: options.makeWriter())
    }

    var body: some Scene {
        // A single-window assistant, so: one window, no tabs, no "New Window".
        // Leaving the defaults in place gave this app a File > New Window that
        // opened a second, independent installer — a genuinely dangerous
        // affordance for something that repartitions a disk, and the kind of
        // detail that makes an app feel un-Mac precisely because the menus are
        // wrong rather than the pixels. `Window` (not `WindowGroup`) also makes
        // Launch Services deliver a bluefin-media-writer:// link to this one
        // window instead of opening a second one for it.
        Window(Strings.appName, id: "main") {
            AppRootView()
                .environmentObject(flow)
                .environmentObject(app)
                .environmentObject(writer)
                .frame(minWidth: 720, minHeight: 560)
                // CFBundleURLTypes (Packaging/Info.plist) registers the
                // scheme; a link opened while the app runs arrives here too.
                .onOpenURL { app.open(link: $0, writer: writer, installStep: flow.step) }
                .task {
                    if let target = options.target {
                        app.open(targetArgument: target, writer: writer, installStep: flow.step)
                    }
                }
        }
        .windowResizability(.contentMinSize)
        .defaultSize(width: 820, height: 620)
        .commands {
            CommandGroup(replacing: .newItem) {}
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }
}

/// The window's content: whichever screen `AppModeModel` says.
struct AppRootView: View {
    @EnvironmentObject private var app: AppModeModel

    var body: some View {
        Group {
            if let move = MoveLaunch.launched {
                // Drive mode only (MoveLaunch): the move flow's first screen.
                MoveWelcomeView(profile: move.0, eligibility: move.1)
            } else {
                screen
            }
        }
        .animation(.easeInOut(duration: 0.18), value: app.screen)
        .alert(Strings.linkErrorTitle, isPresented: Binding(
            get: { app.linkRefusal != nil },
            set: { if !$0 { app.linkRefusal = nil } })
        ) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(app.linkRefusal ?? "")
        }
    }

    @ViewBuilder
    private var screen: some View {
        Group {
            switch app.screen {
            case .welcome: WelcomeView()
            case .chooser: ModeChooserView()
            case .install: ContentView()
            case .write: WriteRootView()
            case .turnedOff: TurnedOffView()
            }
        }
    }
}

/// Command-line switches. Apart from `--target`, only development uses them;
/// a user double-clicking the app gets the bundled helper and the password
/// prompt.
struct LaunchOptions: Equatable {
    /// `--fake-helper PATH`: use a protocol-speaking stand-in
    /// (Fixtures/fake-helper.sh). Writes then run unprivileged through the
    /// events-file path, never through the administrator prompt.
    var fakeHelper: URL?
    /// `--catalog-base-url URL`, passed to `helper catalog --base-url`.
    var catalogBaseURL: String?
    /// `--target ID`: open the writer on that catalog target, as a
    /// bluefin-media-writer://build?target=ID link does (helper/PROTOCOL.md).
    var target: String?

    static func parse(_ arguments: [String]) -> LaunchOptions {
        var options = LaunchOptions()
        var iterator = arguments.dropFirst().makeIterator()
        while let arg = iterator.next() {
            switch arg {
            case "--fake-helper":
                options.fakeHelper = iterator.next().map { URL(fileURLWithPath: $0) }
            case "--catalog-base-url":
                options.catalogBaseURL = iterator.next()
            case "--target":
                options.target = iterator.next() ?? "" // missing value: refused, visibly
            default:
                break // AppKit's own -NSDocumentRevisionsDebugMode etc.
            }
        }
        return options
    }

    /// The helper bundled in Contents/MacOS (scripts/build-app.sh puts it
    /// there), staging into the user's Caches.
    @MainActor
    func makeWriter() -> FlowController {
        let helper = fakeHelper
            ?? Bundle.main.url(forAuxiliaryExecutable: "tunaos-media-helper")
            ?? Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/tunaos-media-helper")
        let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first
            ?? FileManager.default.temporaryDirectory
        let writer = FlowController(
            client: HelperClient(executable: helper),
            writeMode: fakeHelper == nil ? .administrator(prompt: Strings.elevationPrompt) : .eventsFile,
            stagingDirectory: caches.appendingPathComponent("io.projectbluefin.MediaWriter", isDirectory: true)
        )
        writer.catalogBaseURL = catalogBaseURL
        return writer
    }
}

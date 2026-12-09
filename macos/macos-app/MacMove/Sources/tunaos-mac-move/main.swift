import Foundation
import MacMoveCore

// tunaos-mac-move: the command-line face of MacMoveCore, for CI and for
// support logs. It prints JSON only. It changes nothing on the disk.
//
//   tunaos-mac-move profile [--drive-mode]      this Mac: profile + eligibility
//   tunaos-mac-move classify FILE [--drive-mode] a saved profile: eligibility
//   tunaos-mac-move plan FILE|--live --export-bytes N [--linux-bytes N] [--drive-mode]
//                                               a dry-run space plan
//   tunaos-mac-move raw DIR                     raw probe output, for fixtures

func fail(_ message: String) -> Never {
    FileHandle.standardError.write(Data("tunaos-mac-move: \(message)\n".utf8))
    exit(2)
}

func printJSON<T: Encodable>(_ value: T) {
    let encoder = JSONEncoder()
    encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
    guard let data = try? encoder.encode(value) else { fail("cannot encode the result") }
    FileHandle.standardOutput.write(data)
    FileHandle.standardOutput.write(Data("\n".utf8))
}

struct ProfileReport: Encodable {
    var profile: MacProfile
    var eligibility: MoveEligibility
}

var arguments = Array(CommandLine.arguments.dropFirst())
let driveMode = arguments.contains("--drive-mode")
arguments.removeAll { $0 == "--drive-mode" }

switch arguments.first {
case "profile":
    let profile = MacProfileCollector.live().collect()
    printJSON(ProfileReport(profile: profile, eligibility: MoveEligibility.evaluate(profile, driveMode: driveMode)))
case "classify":
    guard arguments.count == 2 else { fail("usage: classify FILE [--drive-mode]") }
    guard let data = FileManager.default.contents(atPath: arguments[1]) else { fail("cannot read \(arguments[1])") }
    do {
        let profile = try MacProfile.decode(data)
        printJSON(ProfileReport(profile: profile, eligibility: MoveEligibility.evaluate(profile, driveMode: driveMode)))
    } catch {
        fail("not a Mac profile: \(error)")
    }
case "plan":
    // plan (FILE | --live) --export-bytes N [--linux-bytes N] [--drive-mode]
    // A dry run: it reads the profile (and its read-only resize limits) and
    // prints the plan. It never runs the resize command.
    var source: String?
    var exportBytes: Int64?
    var linuxBytes: Int64?
    var iterator = arguments.dropFirst().makeIterator()
    while let arg = iterator.next() {
        switch arg {
        case "--export-bytes": exportBytes = iterator.next().flatMap { Int64($0) }
        case "--linux-bytes": linuxBytes = iterator.next().flatMap { Int64($0) }
        default: source = arg
        }
    }
    guard let source, let exportBytes else { fail("usage: plan FILE|--live --export-bytes N [--linux-bytes N]") }
    let profile: MacProfile
    if source == "--live" {
        profile = MacProfileCollector.live().collect()
    } else {
        guard let data = FileManager.default.contents(atPath: source) else { fail("cannot read \(source)") }
        do { profile = try MacProfile.decode(data) } catch { fail("not a Mac profile: \(error)") }
    }
    struct PlanReport: Encodable {
        var request: PlanRequest
        var decision: String
        var plan: SpacePlan?
        var refusal: PlanRefusal?
        var limits: MacProfile.ResizeLimits?
    }
    let request = PlanRequest(exportBytes: exportBytes, linuxSpaceBytes: linuxBytes)
    switch SpacePlanner.plan(profile, request, driveMode: driveMode) {
    case .plan(let plan):
        printJSON(PlanReport(request: request, decision: "plan", plan: plan, limits: profile.disk.resizeLimits))
    case .refused(let refusal):
        printJSON(PlanReport(request: request, decision: "refused", refusal: refusal, limits: profile.disk.resizeLimits))
    }
case "raw":
    guard arguments.count == 2 else { fail("usage: raw DIR") }
    let directory = URL(fileURLWithPath: arguments[1], isDirectory: true)
    try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    let runner = ProcessRunner()
    var commands = MacProfileCollector.probeCommands()
    if let info = try? ProbeParsers.diskInfo(plist: runner.run(commands["diskInfo"]!).output),
       let container = info.containerReference {
        commands["resizeLimits"] = MacProfileCollector.resizeLimitsCommand(container: container)
    }
    var statuses: [String: Int32] = [:]
    for (name, command) in commands.sorted(by: { $0.key < $1.key }) {
        let result = runner.run(command)
        statuses[name] = result.status
        try? result.output.write(to: directory.appendingPathComponent(name))
    }
    let sysctl = LiveSysctl()
    var values: [String: String] = [:]
    for name in ["hw.optional.arm64", "kern.hv_vmm_present", "sysctl.proc_translated"] {
        values[name] = sysctl.int(name).map(String.init) ?? "unreadable"
    }
    for name in ["hw.model", "machdep.cpu.brand_string"] {
        values[name] = sysctl.string(name) ?? "unreadable"
    }
    struct Raw: Encodable { var statuses: [String: Int32]; var sysctl: [String: String] }
    printJSON(Raw(statuses: statuses, sysctl: values))
default:
    fail("usage: tunaos-mac-move profile|classify FILE|plan FILE|--live --export-bytes N|raw DIR [--drive-mode]")
}

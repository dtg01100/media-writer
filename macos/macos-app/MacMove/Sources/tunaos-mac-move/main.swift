import Foundation
import MacMoveCore

// tunaos-mac-move: the command-line face of MacMoveCore, for CI and for
// support logs. It prints JSON only.
//
//   profile                       this Mac: profile and eligibility
//   classify FILE                 a saved profile: eligibility
//   plan FILE|--live --export-bytes N [--linux-bytes N]
//                                 the space plan (a dry run: reads only)
//   shrink --export-bytes N --whole-disk DISK [--linux-bytes N] [--stub-info FILE]
//                                 FILE gets stub_info.json (roles, PARTUUIDs)
//                                 plan, then run the resize. CHANGES THE DISK.
//                                 The container must be on DISK.
//   raw DIR                       raw probe output, for fixtures
//
// --image-rehearsal accepts a container on a disk image (an external disk);
// only mac-move-rehearsal.sh uses it.
// Options for all: --drive-mode (accept a virtual Mac), --volume PATH (the
// volume whose container to read; "/" by default, a disk image in the
// rehearsal).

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

struct Options {
    var command = ""
    var positional: [String] = []
    var driveMode = false
    var imageRehearsal = false
    var volume = "/"
    var exportBytes: Int64?
    var linuxBytes: Int64?
    var wholeDisk: String?
    var stubInfo: String?

    static func parse(_ arguments: [String]) -> Options {
        var options = Options()
        var iterator = arguments.makeIterator()
        options.command = iterator.next() ?? ""
        while let arg = iterator.next() {
            switch arg {
            case "--drive-mode": options.driveMode = true
            case "--image-rehearsal": options.imageRehearsal = true
            case "--volume":
                guard let path = iterator.next() else { fail("--volume needs a path") }
                options.volume = path
            case "--export-bytes": options.exportBytes = iterator.next().flatMap { Int64($0) }
            case "--linux-bytes": options.linuxBytes = iterator.next().flatMap { Int64($0) }
            case "--whole-disk": options.wholeDisk = iterator.next()
            case "--stub-info": options.stubInfo = iterator.next()
            default: options.positional.append(arg)
            }
        }
        return options
    }
}

struct ProfileReport: Encodable {
    var profile: MacProfile
    var eligibility: MoveEligibility
}

struct PlanReport: Encodable {
    var request: PlanRequest
    var decision: String
    var plan: SpacePlan?
    var refusal: PlanRefusal?
    var limits: MacProfile.ResizeLimits?
}

func loadProfile(_ source: String, volume: String) -> MacProfile {
    if source == "--live" { return MacProfileCollector.live(volume: volume).collect() }
    guard let data = FileManager.default.contents(atPath: source) else { fail("cannot read \(source)") }
    do { return try MacProfile.decode(data) } catch { fail("not a Mac profile: \(error)") }
}

func planReport(_ profile: MacProfile, _ options: Options) -> (PlanReport, SpacePlan?) {
    guard let exportBytes = options.exportBytes else { fail("--export-bytes N is required") }
    let request = PlanRequest(exportBytes: exportBytes, linuxSpaceBytes: options.linuxBytes)
    switch SpacePlanner.plan(profile, request, driveMode: options.driveMode,
                             imageRehearsal: options.imageRehearsal) {
    case .plan(let plan):
        return (PlanReport(request: request, decision: "plan", plan: plan, limits: profile.disk.resizeLimits), plan)
    case .refused(let refusal):
        return (PlanReport(request: request, decision: "refused", refusal: refusal,
                           limits: profile.disk.resizeLimits), nil)
    }
}

let options = Options.parse(Array(CommandLine.arguments.dropFirst()))

switch options.command {
case "profile":
    let profile = MacProfileCollector.live(volume: options.volume).collect()
    printJSON(ProfileReport(profile: profile,
                            eligibility: MoveEligibility.evaluate(profile, driveMode: options.driveMode,
                                                                 imageRehearsal: options.imageRehearsal)))

case "classify":
    guard options.positional.count == 1 else { fail("usage: classify FILE [--drive-mode]") }
    let profile = loadProfile(options.positional[0], volume: options.volume)
    printJSON(ProfileReport(profile: profile,
                            eligibility: MoveEligibility.evaluate(profile, driveMode: options.driveMode,
                                                                 imageRehearsal: options.imageRehearsal)))

case "plan":
    guard options.positional.count == 1 else { fail("usage: plan FILE|--live --export-bytes N") }
    printJSON(planReport(loadProfile(options.positional[0], volume: options.volume), options).0)

case "shrink":
    guard let wholeDisk = options.wholeDisk else { fail("shrink needs --whole-disk DISK") }
    let profile = MacProfileCollector.live(volume: options.volume).collect()
    let (report, plan) = planReport(profile, options)
    guard let plan else {
        printJSON(report)
        exit(1)
    }
    let shrink = ContainerShrinker(runner: ProcessRunner())
        .shrink(plan: plan, profile: profile, wholeDisk: wholeDisk, volume: options.volume)
    struct ShrinkOutput: Encodable { var plan: PlanReport; var shrink: ShrinkReport }
    printJSON(ShrinkOutput(plan: report, shrink: shrink))
    if let path = options.stubInfo, let stub = shrink.stubInfo {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        guard let data = try? encoder.encode(stub),
              FileManager.default.createFile(atPath: path, contents: data) else {
            fail("cannot write \(path)")
        }
    }
    exit(shrink.outcome == .done ? 0 : 1)

case "raw":
    guard options.positional.count == 1 else { fail("usage: raw DIR") }
    let directory = URL(fileURLWithPath: options.positional[0], isDirectory: true)
    try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    let runner = ProcessRunner()
    var commands = MacProfileCollector.probeCommands(volume: options.volume)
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
    fail("usage: tunaos-mac-move profile|classify|plan|shrink|raw [options]")
}

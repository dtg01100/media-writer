using System.Text.RegularExpressions;

namespace Wootc.Shell.Core.MediaWriter;

// What a link or --target asks for: a catalog target id and, for a prepared
// installer image, its cell and optional manifest digest ("" when absent).
public sealed record LaunchRequest(string TargetId, string Cell = "", string Digest = "");

// A parsed link: exactly one of Request and Refusal is set. A refusal is the
// visible message; nothing is selected from a refused link.
public sealed record LaunchParse(LaunchRequest? Request, string? Refusal)
{
    public static LaunchParse Accept(LaunchRequest request) => new(request, null);
    public static LaunchParse Refuse(string message) => new(null, message);
}

// helper/PROTOCOL.md "Opening the app on a target":
//   bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64[&cell=REF&digest=sha256:…]
//   Wootc.Shell.exe --target yellowfin:gnome:linux/amd64
// The setup registers the scheme so Windows passes the link as the only
// argument. Only the form is checked here; whether the catalog offers the
// target, and whether a write is running, is MediaWriterFlow's decision.
public static partial class LaunchLink
{
    public const string Scheme = "bluefin-media-writer";
    public const string NotABuildLink = "This link cannot be opened. A Bluefin Media Writer link is bluefin-media-writer://build with exactly one target.";
    public const string BadCell = "This link cannot be opened. It names the installer image or its digest more than once, names an empty image, or its image is not a registry reference.";
    public const string BadDigest = "This link cannot be opened. Its image digest is not sha256: followed by 64 hexadecimal digits, or it names no image.";

    public static string BadTarget(string id) => $"This link cannot be opened. \"{id}\" is not a catalog target such as yellowfin:gnome:linux/amd64.";

    // The launch request in the process arguments, or null when there is
    // none. The first link or --target wins.
    public static LaunchParse? FromArguments(IReadOnlyList<string> arguments)
    {
        for (int index = 0; index < arguments.Count; index++)
        {
            string argument = arguments[index];
            if (argument.StartsWith(Scheme + ":", StringComparison.OrdinalIgnoreCase)) return Parse(argument);
            if (argument.StartsWith("--target=", StringComparison.Ordinal)) return FromTarget(argument["--target=".Length..]);
            if (argument == "--target")
                return index + 1 < arguments.Count ? FromTarget(arguments[index + 1]) : LaunchParse.Refuse(BadTarget(""));
        }
        return null;
    }

    public static LaunchParse FromTarget(string id) =>
        IsTargetId(id) ? LaunchParse.Accept(new LaunchRequest(id)) : LaunchParse.Refuse(BadTarget(id));

    public static LaunchParse Parse(string link)
    {
        string prefix = Scheme + "://";
        if (!link.StartsWith(prefix, StringComparison.OrdinalIgnoreCase)) return LaunchParse.Refuse(NotABuildLink);
        string rest = link[prefix.Length..];
        int fragment = rest.IndexOf('#');
        if (fragment >= 0) rest = rest[..fragment];
        int question = rest.IndexOf('?');
        string action = question < 0 ? rest : rest[..question];
        if (!action.Equals("build", StringComparison.OrdinalIgnoreCase) && !action.Equals("build/", StringComparison.OrdinalIgnoreCase))
            return LaunchParse.Refuse(NotABuildLink);
        var parameters = new Dictionary<string, List<string>>(StringComparer.Ordinal);
        if (question >= 0)
            foreach (string pair in rest[(question + 1)..].Split('&', StringSplitOptions.RemoveEmptyEntries))
            {
                int equals = pair.IndexOf('=');
                string name = Uri.UnescapeDataString(equals < 0 ? pair : pair[..equals]);
                string value = equals < 0 ? "" : Uri.UnescapeDataString(pair[(equals + 1)..]);
                if (!parameters.TryGetValue(name, out var values)) parameters[name] = values = [];
                values.Add(value);
            }
        List<string> Values(string name) => parameters.TryGetValue(name, out var values) ? values : [];
        var targets = Values("target");
        if (targets.Count != 1 || targets[0].Length == 0) return LaunchParse.Refuse(NotABuildLink);
        if (!IsTargetId(targets[0])) return LaunchParse.Refuse(BadTarget(targets[0]));
        var cells = Values("cell");
        var digests = Values("digest");
        if (cells.Count > 1 || digests.Count > 1 || cells is [""]) return LaunchParse.Refuse(BadCell);
        if (digests.Count == 1 && (cells.Count == 0 || !DigestPattern().IsMatch(digests[0]))) return LaunchParse.Refuse(BadDigest);
        if (cells.Count == 1 && !CellRefPattern().IsMatch(cells[0])) return LaunchParse.Refuse(BadCell);
        return LaunchParse.Accept(new LaunchRequest(targets[0], cells.Count == 1 ? cells[0] : "", digests.Count == 1 ? digests[0] : ""));
    }

    // base:desktop:os/arch[/variant], lower-case a-z 0-9 . _ -
    public static bool IsTargetId(string id) => TargetIdPattern().IsMatch(id);

    // Is the cell in the registry and organization of the target's own image?
    // A link is not a source of trust: any page can open one. The catalog is.
    public static bool CellInNamespace(string cell, string? image)
    {
        if (string.IsNullOrEmpty(image)) return false;
        string[] parts = image.Split('/');
        if (parts.Length < 3 || parts[0].Length == 0 || parts[1].Length == 0) return false;
        return cell.StartsWith($"{parts[0]}/{parts[1]}/", StringComparison.Ordinal);
    }

    [GeneratedRegex(@"\A[a-z0-9._-]+:[a-z0-9._-]+:[a-z0-9._-]+/[a-z0-9._-]+(/[a-z0-9._-]+)?\z")]
    private static partial Regex TargetIdPattern();

    // host[/path]:tag or host/path@sha256:…, the shape the website produces.
    // A folder on this computer, an engine option and a path with ".." do not
    // have this shape.
    [GeneratedRegex(@"\A[a-z0-9.-]*[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5})?(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|@sha256:[0-9a-f]{64})\z")]
    private static partial Regex CellRefPattern();

    [GeneratedRegex(@"\Asha256:[0-9a-fA-F]{64}\z")]
    private static partial Regex DigestPattern();
}

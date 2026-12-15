using Wootc.Shell.Engine;

namespace Wootc.Shell.Core;

// The pages of "Move this PC to <distribution>". Each page is one step, in
// the order of the Linux and macOS apps: choose a system, account and disk,
// review, progress, done. Status covers the automatic startup read. Manage
// covers an installation that the engine found at startup.
public enum MigratePage { Status, System, Account, Review, Progress, Done, Manage }

// What the status page offers: start the startup read again, or read the
// list of systems again.
public enum MigrateRetry { None, Connect, ReadConfiguration }

public sealed record MigrateStatus(string Title, string Body, bool Busy, MigrateRetry Retry, string RetryLabel);

// The facts that select the page. Requested is the step that the person
// went to with Next or Back.
public sealed record MigrateView(ConnectionState Connection, StartupRoute Route, bool Configured,
    InstallGateState Gate, bool HasProgress, MigratePage Requested);

public static class MigrateFlow
{
    public const string Intro = "The app reads this PC first. It changes nothing until you confirm the installation.";
    public const string SystemIntro = "Choose the system to install beside Windows. Stable systems are first in the list.";
    public const string AccountIntro = "Make the account that you use to sign in to Linux. Then choose where Linux keeps its disk.";
    public const string Next = "Next";
    public const string Back = "Back";
    public const string CheckAgain = "Check again";
    public const string Stable = "Stable";
    public const string Experimental = "Experimental";

    public static MigratePage Page(MigrateView view)
    {
        // The install of this session keeps its progress and done pages,
        // whatever happens to the startup connection.
        if (view.HasProgress && view.Gate is InstallGateState.Finished or InstallGateState.Restarting) return MigratePage.Done;
        if (view.HasProgress && view.Gate is InstallGateState.Confirming or InstallGateState.Started or InstallGateState.Cancelling or InstallGateState.Failed)
            return MigratePage.Progress;
        if (view.Connection != ConnectionState.Ready) return MigratePage.Status;
        // An installation that exists: Manage, until Reinstall reads the list of systems.
        if (view.Route != StartupRoute.Assessment && (!view.Configured || view.Requested == MigratePage.Manage)) return MigratePage.Manage;
        if (!view.Configured) return MigratePage.Status;
        return view.Requested is MigratePage.Account or MigratePage.Review ? view.Requested : MigratePage.System;
    }

    // The step line above the title of a form page.
    public static string Step(MigratePage page) => page switch
    {
        MigratePage.System => "Step 1 of 3",
        MigratePage.Account => "Step 2 of 3",
        MigratePage.Review => "Step 3 of 3",
        _ => "",
    };

    public static string Title(MigratePage page) => page switch
    {
        MigratePage.System => "Choose a system",
        MigratePage.Account => "Your account and disk",
        MigratePage.Review => "Check and confirm",
        _ => "",
    };

    // The status page, from the connection and the read of the list of systems.
    public static MigrateStatus Status(ConnectionState connection, string? problem, bool configurationFailed) => connection switch
    {
        ConnectionState.Offline => new("Checking this PC",
            "The app must read this PC before it can offer a system. Windows asks for administrator permission first.", false, MigrateRetry.Connect, "Check this PC"),
        ConnectionState.RequestingPermission => new("Checking this PC",
            "Windows asks for administrator permission. Then the app reads this PC.", true, MigrateRetry.None, ""),
        ConnectionState.PermissionDeclined => new("Administrator permission is necessary",
            string.IsNullOrEmpty(problem) ? "Windows did not give administrator permission. Choose Try again, then choose Yes when Windows asks." : problem,
            false, MigrateRetry.Connect, "Try again"),
        ConnectionState.Unavailable => new("The app could not read this PC",
            string.IsNullOrEmpty(problem) ? "Choose Try again." : problem, false, MigrateRetry.Connect, "Try again"),
        ConnectionState.DisconnectPending => new("Closing the connection", problem ?? "", true, MigrateRetry.None, ""),
        _ => configurationFailed
            ? new("The list of systems is not available",
                "The app could not read the list of systems. Open Details below to see why, or choose Try again.", false, MigrateRetry.ReadConfiguration, "Try again")
            : new("Checking this PC", "Reading the list of systems for this PC…", true, MigrateRetry.None, ""),
    };

    // Stable systems first; the engine's order stays inside each group.
    public static IReadOnlyList<ConfigurationImage> Ordered(IEnumerable<ConfigurationImage> images) =>
        images.OrderBy(image => image.Status == "green" ? 0 : 1).ToArray();

    public static string StatusLabel(ConfigurationImage image) => image.Status == "green" ? Stable : Experimental;

    // The display rule (catalog/README.md "Display names" in the monorepo):
    // the desktop first for a TunaOS image, the product name first for any other.
    public const string TunaOSRegistry = "ghcr.io/tuna-os/";

    private static bool IsTunaOS(ConfigurationImage image) => image.ImageRef.StartsWith(TunaOSRegistry, StringComparison.Ordinal);

    // "TunaOS GNOME (Fedora base)", or "Bluefin". The code name is never part of it.
    public static string ImageTitle(ConfigurationImage image)
    {
        if (!IsTunaOS(image)) return image.Name;
        string title = $"TunaOS {(image.DesktopName.Length == 0 ? image.Name : image.DesktopName)}";
        return image.Distinguisher.Length == 0 ? title : $"{title} ({image.Distinguisher} base)";
    }

    // "Based on Fedora 44", or "GNOME, based on Universal Blue (Fedora)".
    public static string ImageSubtitle(ConfigurationImage image)
    {
        string basedOn = image.Base.Length == 0 ? "" : $"Based on {image.Base}";
        if (IsTunaOS(image)) return basedOn;
        if (image.DesktopName.Length != 0 && image.Base.Length != 0) return $"{image.DesktopName}, based on {image.Base}";
        return image.DesktopName.Length != 0 ? image.DesktopName : basedOn;
    }

    // Small print under a TunaOS entry: "Code name: Bonito", or "" when the
    // title already shows the name.
    public static string ImageCodeName(ConfigurationImage image) =>
        IsTunaOS(image) && image.DesktopName.Length != 0 && image.Name.Length != 0 ? $"Code name: {image.Name}" : "";

    // The second line of an entry in the list of systems: the subtitle, then the status.
    public static string ImageDetail(ConfigurationImage image) =>
        ImageSubtitle(image) is { Length: > 0 } subtitle ? $"{subtitle} · {StatusLabel(image)}" : StatusLabel(image);

    // The accessible name of one entry in the list of systems.
    public static string ImageName(ConfigurationImage image) =>
        $"{ImageTitle(image)}, {ImageDetail(image)}" + (image.Admitted ? "" : $". {image.AdmissionBlockedReason}");

    // Why Next is not available on the system page, or "".
    public static string SystemProblem(ConsumerConfiguration model) =>
        model.SelectedImage is not { } image ? "Choose a system."
        : !image.Admitted ? image.AdmissionBlockedReason : "";

    // The review page: the plan in plain words.
    public static IReadOnlyList<string> Review(ConsumerConfiguration model)
    {
        var lines = new List<string>();
        if (model.SelectedImage is { } image) lines.Add($"The app installs {ImageTitle(image)} beside Windows.");
        lines.Add($"Your user name is {model.Username}.");
        if (model.Hostname.Length != 0) lines.Add($"The computer name is {model.Hostname}.");
        if (model.SelectedStorage is { } storage) lines.Add(storage.NewVolume
            ? $"Linux gets a {model.DiskSizeGb} GB disk on a new drive. The app makes it from free space on drive {storage.DriveLetter}:, which stays encrypted."
            : $"Linux gets a {model.DiskSizeGb} GB disk on drive {storage.DriveLetter}:.");
        lines.Add(model.Encryption switch
        {
            "luks-passphrase" => "A passphrase protects the Linux disk.",
            "tpm2-luks" => "The TPM chip of this PC protects the Linux disk.",
            _ => "The Linux disk is not encrypted.",
        });
        if (model.WindowsLook) lines.Add("Linux uses a familiar Windows appearance.");
        if (model.ReplaceWindows) lines.Add(ReplaceWindowsReview(model.DiskSizeGb));
        var apps = model.DetectedApps.Where(app => model.IsAppSelected(app.Flatpak)).Select(app => app.Name).ToArray();
        if (apps.Length == 1) lines.Add($"The app installs 1 app from Flathub: {apps[0]}.");
        else if (apps.Length > 1) lines.Add($"The app installs {apps.Length} apps from Flathub: {string.Join(", ", apps)}.");
        lines.Add("Windows and your files stay on this PC.");
        return lines;
    }

    // "Replace Windows": the choice on the account page and its review line.
    // Plain words only: Windows stays until the person is sure.
    public const string ReplaceWindowsChoice = "Get ready to replace Windows later";
    public const string ReplaceWindowsDetail = "Windows stays until you are sure. The app also sets aside space on drive C: now, so that Linux can move there later. If you uninstall, you can give the space back to Windows.";
    public static string ReplaceWindowsReview(int diskSizeGb) =>
        $"The app sets aside {diskSizeGb + 1} GB on drive C: for when you replace Windows. Windows stays until you are sure.";

    // The manage page's line for a startup route without its own screen.
    public static string ManageNote(StartupRoute route) => route == StartupRoute.Progress
        ? "An installation is running on this PC. Keep the PC on until it finishes." : "";

    // The done page's way back to Windows only.
    public static string WayBack(Branding brand) =>
        $"Windows stays the default system. To remove {brand.Name} later, start Windows, open {brand.ProductName} and choose {MaintenanceText.Uninstall(brand)}.";
}

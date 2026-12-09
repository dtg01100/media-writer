using System.Runtime.InteropServices;

namespace Wootc.Shell.Core.MediaWriter;

public enum WriterScreen { Loading, CatalogFailed, Choose, Confirm, Working, Done, Failed, Cancelled }
public enum WriterStage { None, Staging, Writing, Cancelling }

public sealed record WriterImage(string TargetId, string Label, CatalogTarget Target);
public sealed record WriterDrive(string Id, string Label, HelperDrive Drive);

// The "Write a USB installer" mode: pick an image and a USB stick, confirm
// the erase, then the helper stages the image (medium for a linked cell,
// build otherwise) and writes it elevated with a read-back check. All state
// the window shows comes from here; the window only renders it.
public sealed class MediaWriterFlow
{
    private readonly IMediaHelper helper;
    private readonly string cacheDirectory;
    private readonly string hostPlatform;
    private HelperCatalog? catalog;
    private LaunchRequest? pendingLink;
    private LaunchRequest? linkedSource;
    private CancellationTokenSource? job;
    private bool loadingCatalog;
    private readonly List<string> details = [];

    public MediaWriterFlow(IMediaHelper helper, string cacheDirectory, string hostPlatform)
    {
        this.helper = helper;
        this.cacheDirectory = cacheDirectory;
        this.hostPlatform = hostPlatform;
    }

    public event Action? Changed;
    public WriterScreen Screen { get; private set; } = WriterScreen.Loading;
    public WriterStage Stage { get; private set; }
    public IReadOnlyList<WriterImage> Images { get; private set; } = [];
    public WriterImage? SelectedImage { get; private set; }
    public IReadOnlyList<WriterDrive> Drives { get; private set; } = [];
    public WriterDrive? SelectedDrive { get; private set; }
    public bool ReadingDrives { get; private set; }
    // Why the catalog or the drive list could not be read; "" otherwise.
    public string Problem { get; private set; } = "";
    // What happened to the last link: its refusal, or what it opened.
    public string LinkMessage { get; private set; } = "";
    public bool LinkRefused { get; private set; }
    public string ProgressTitle { get; private set; } = "";
    public string ProgressMessage { get; private set; } = "";
    public double? ProgressFraction { get; private set; }
    public HelperOutcome? Outcome { get; private set; }
    public HelperDone? Written { get; private set; }
    public IReadOnlyList<string> Details => details;
    // The cell the selected image is fetched from ("" = an ISO build).
    public string SourceCell => linkedSource is { } source && source.TargetId == SelectedImage?.TargetId ? source.Cell : "";
    public string SourceDigest => SourceCell.Length != 0 ? linkedSource!.Digest : "";
    public bool CanContinue => Screen == WriterScreen.Choose && SelectedImage is not null && SelectedDrive is not null && !ReadingDrives;
    public string StagedPath => Path.Combine(cacheDirectory, SourceCell.Length != 0 ? "staged.img" : "staged.iso");

    public static string HostPlatform() => RuntimeInformation.OSArchitecture == Architecture.Arm64 ? "linux/arm64" : "linux/amd64";

    public async Task LoadAsync()
    {
        if (catalog is not null || loadingCatalog) return;
        loadingCatalog = true;
        Screen = WriterScreen.Loading;
        Problem = "";
        Raise();
        var outcome = await helper.RunAsync(["catalog"], false, _ => { }, CancellationToken.None);
        loadingCatalog = false;
        if (outcome.Result is not HelperCatalog received || !outcome.Succeeded)
        {
            Problem = $"The list of installer images could not be read: {outcome.Message}";
            Screen = WriterScreen.CatalogFailed;
            Raise();
            return;
        }
        catalog = received;
        Images = received.Targets.Where(IsDefaultChoice).Select(target => new WriterImage(target.Id, Label(target, false), target)).ToArray();
        SelectedImage = Images.FirstOrDefault(image => image.TargetId == received.DefaultTarget) ?? Images.FirstOrDefault();
        Screen = WriterScreen.Choose;
        if (pendingLink is { } link) { pendingLink = null; Apply(link); }
        Raise();
        await RefreshDrivesAsync();
    }

    // A link or --target. Opened once the catalog is loaded; refused with a
    // visible message while a write runs, or when the catalog does not offer
    // the target. A refused link selects nothing.
    public void OpenLink(LaunchParse link)
    {
        if (Screen == WriterScreen.Working) { Refuse("A write is running, so the link was not opened."); return; }
        if (link.Request is not { } request) { Refuse(link.Refusal ?? LaunchLink.NotABuildLink); return; }
        if (catalog is null)
        {
            pendingLink = request;
            LinkRefused = false;
            LinkMessage = "The link opens once the list of installer images has loaded.";
            Raise();
            return;
        }
        Apply(request);
        Raise();
    }

    private void Apply(LaunchRequest request)
    {
        var target = catalog!.Targets.FirstOrDefault(candidate => candidate.Id == request.TargetId);
        if (target is null) { Refuse($"This link cannot be opened. The catalog does not offer {request.TargetId}."); return; }
        if (request.Cell.Length != 0 && !LaunchLink.CellInNamespace(request.Cell, target.Image))
        {
            Refuse($"This link cannot be opened. The prepared installer image {request.Cell} is outside the registry and organization of {target.Image}.");
            return;
        }
        var image = Images.FirstOrDefault(candidate => candidate.TargetId == target.Id);
        if (image is null)
        {
            // Any catalog target is accepted, including editions and
            // platforms the list does not show by default.
            image = new WriterImage(target.Id, Label(target, true), target);
            Images = [.. Images, image];
        }
        SelectedImage = image;
        linkedSource = request;
        LinkRefused = false;
        LinkMessage = request.Cell.Length == 0 ? $"Opened from a link: {image.Label}."
            : $"Opened from a link: {image.Label}, from the prepared installer image {request.Cell}.";
        if (Screen is WriterScreen.Confirm or WriterScreen.Done or WriterScreen.Failed or WriterScreen.Cancelled) Screen = WriterScreen.Choose;
    }

    private void Refuse(string message)
    {
        LinkRefused = true;
        LinkMessage = message;
        Raise();
    }

    public void SelectImage(string? targetId)
    {
        if (Screen != WriterScreen.Choose) return;
        SelectedImage = Images.FirstOrDefault(image => image.TargetId == targetId);
        Raise();
    }

    public void SelectDrive(string? id)
    {
        if (Screen != WriterScreen.Choose) return;
        SelectedDrive = Drives.FirstOrDefault(drive => drive.Id == id);
        Raise();
    }

    public async Task RefreshDrivesAsync()
    {
        if (Screen != WriterScreen.Choose || ReadingDrives) return;
        ReadingDrives = true;
        Problem = "";
        Raise();
        try { Directory.CreateDirectory(cacheDirectory); }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { /* The helper reports the missing path. */ }
        // The disk that holds the staged image is never offered.
        var outcome = await helper.RunAsync(["drives", "--exclude", cacheDirectory], false, _ => { }, CancellationToken.None);
        ReadingDrives = false;
        if (outcome.Result is not HelperDrives received || !outcome.Succeeded)
        {
            Problem = $"The USB drives could not be listed: {outcome.Message}";
            Drives = [];
        }
        else Drives = received.Drives.Where(drive => !drive.SystemDisk).Select(drive => new WriterDrive(drive.Id, MediaWriterText.DriveLabel(drive), drive)).ToArray();
        // A drive that is no longer listed is no longer selected.
        SelectedDrive = Drives.FirstOrDefault(drive => drive.Id == SelectedDrive?.Id);
        Raise();
    }

    public void Continue()
    {
        if (!CanContinue) return;
        Screen = WriterScreen.Confirm;
        Raise();
    }

    // From the confirmation, or after a finished, failed or cancelled write.
    public void Back()
    {
        if (Screen is not (WriterScreen.Confirm or WriterScreen.Done or WriterScreen.Failed or WriterScreen.Cancelled)) return;
        bool refresh = Screen != WriterScreen.Confirm;
        Screen = WriterScreen.Choose;
        Stage = WriterStage.None;
        Raise();
        if (refresh) _ = RefreshDrivesAsync();
    }

    // The confirmed erase: stage the image, then write it elevated.
    public async Task WriteAsync()
    {
        if (Screen != WriterScreen.Confirm || SelectedImage is not { } image || SelectedDrive is not { } drive) return;
        using var cancel = new CancellationTokenSource();
        job = cancel;
        string cell = SourceCell, digest = SourceDigest, staged = StagedPath;
        Screen = WriterScreen.Working;
        Outcome = null;
        Written = null;
        details.Clear();
        try
        {
            Directory.CreateDirectory(cacheDirectory);
            Stage = WriterStage.Staging;
            Show(cell.Length != 0 ? MediaWriterText.Downloading : MediaWriterText.Building, "", null);
            string[] staging = cell.Length != 0 ? ["medium", "--cell", cell, "--out", staged] : ["build", "--target", image.TargetId, "--out", staged];
            var stagedOutcome = await helper.RunAsync(staging, false, Receive, cancel.Token);
            if (!stagedOutcome.Succeeded) { Finish(stagedOutcome); return; }
            var done = stagedOutcome.Done!;
            if (cell.Length != 0 && done.Verified != true)
            {
                Finish(Failure("verify-mismatch", "The installer image did not pass its check after the download. Nothing was written."));
                return;
            }
            if (digest.Length != 0 && !string.Equals(done.Manifest, digest, StringComparison.OrdinalIgnoreCase))
            {
                Finish(Failure("verify-mismatch", $"The installer image is not the one the link names (link: {digest}, downloaded: {done.Manifest ?? "none"}). Nothing was written."));
                return;
            }
            if (cancel.IsCancellationRequested) { Finish(new(HelperOutcomeKind.Cancelled, null, null, "cancelled", "Cancelled.")); return; }
            Stage = WriterStage.Writing;
            Show(MediaWriterText.Writing, "Windows asks for administrator permission to write the USB stick.", null);
            var written = await helper.RunAsync(["write", "--iso", staged, "--device", drive.Id], true, Receive, cancel.Token);
            if (written.Succeeded && written.Done!.Verified != true)
                written = Failure("verify-mismatch", "The USB stick was written, but the helper did not confirm the read-back check. Do not use it.");
            if (written.Succeeded)
            {
                Written = written.Done;
                TryDelete(staged);
            }
            Finish(written);
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            Finish(Failure("storage", $"The installer image could not be stored in {cacheDirectory}: {error.Message}"));
        }
        finally { job = null; }
    }

    public void Cancel()
    {
        if (Screen != WriterScreen.Working || job is null || Stage == WriterStage.Cancelling) return;
        Stage = WriterStage.Cancelling;
        ProgressMessage = "Cancelling…";
        job.Cancel();
        Raise();
    }

    private void Receive(HelperEvent update)
    {
        switch (update)
        {
            case HelperProgress progress:
                if (Stage == WriterStage.Cancelling) return;
                ProgressTitle = MediaWriterText.Phase(progress.Phase, ProgressTitle);
                ProgressMessage = progress.Message;
                ProgressFraction = progress.Fraction;
                break;
            case HelperLog log when log.Message.Length != 0:
                if (details.Count == 50) details.RemoveAt(0);
                details.Add(log.Level == "warn" ? $"Warning: {log.Message}" : log.Message);
                break;
            default: return;
        }
        Raise();
    }

    private void Show(string title, string message, double? fraction)
    {
        ProgressTitle = title;
        ProgressMessage = message;
        ProgressFraction = fraction;
        Raise();
    }

    private void Finish(HelperOutcome outcome)
    {
        Outcome = outcome;
        Stage = WriterStage.None;
        Screen = outcome.Kind switch
        {
            HelperOutcomeKind.Succeeded => WriterScreen.Done,
            HelperOutcomeKind.Cancelled => WriterScreen.Cancelled,
            _ => WriterScreen.Failed,
        };
        Raise();
    }

    private static HelperOutcome Failure(string kind, string message) => new(HelperOutcomeKind.Failed, null, null, kind, message);

    private bool IsDefaultChoice(CatalogTarget target) =>
        target.Platform == hostPlatform && target.Edition == "standard" && target.Hardware == "generic";

    private string Label(CatalogTarget target, bool qualified)
    {
        string Name(IReadOnlyList<CatalogLabel> labels, string id) => labels.FirstOrDefault(label => label.Id == id)?.Label is { Length: > 0 } label ? label : id;
        // Desktop first (catalog/README.md "Display names"): "TunaOS GNOME · based on Fedora 44".
        string label = $"TunaOS {Name(catalog!.Desktops, target.Desktop)} · based on {Name(catalog.Bases, target.Base)}";
        return qualified ? $"{label} ({target.Edition}, {target.Hardware}, {target.Platform})" : label;
    }

    private void Raise() => Changed?.Invoke();

    private static void TryDelete(string path)
    {
        try { File.Delete(path); }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }
}

public static class MediaWriterText
{
    public const string WriteMode = "Write a USB installer";
    public const string Downloading = "Downloading the installer image";
    public const string Building = "Building the installer image";
    public const string Writing = "Writing to the USB stick";
    public const string Verifying = "Checking the USB stick";

    public static string MigrateMode(string distributionName) => $"Move this PC to {distributionName}";

    public static string Phase(string phase, string current) => phase switch
    {
        "download" => Downloading,
        "unpack" or "overlay" or "erofs" or "esp" or "iso" => Building,
        "write" => Writing,
        "verify" => Verifying,
        _ => current,
    };

    public static string Size(long bytes) => bytes >= 1_000_000_000 ? $"{bytes / 1e9:0.#} GB" : $"{bytes / 1e6:0} MB";

    public static string DriveLabel(HelperDrive drive)
    {
        string name = drive.Name.Length != 0 ? drive.Name : "Unnamed drive";
        string mounted = drive.Mounted.Count == 0 ? "" : $", in use as {string.Join(", ", drive.Mounted)}";
        return $"{name} — {Size(drive.SizeBytes)} ({drive.Bus}, {drive.Path}{mounted})";
    }

    public static string EraseWarning(WriterImage image, WriterDrive drive) =>
        $"Everything on {drive.Label} will be erased and replaced with the {image.Label} installer. This cannot be undone.";

    public static string DoneBody(WriterImage? image, HelperDone written) =>
        $"The {image?.Label ?? "system"} installer is on the USB stick, and reading it back matched what was written ({Size(written.Bytes)}). You can remove the stick.";

    public static string FailureTitle(HelperOutcome outcome) => outcome.Kind == HelperOutcomeKind.ElevationDeclined ? "Permission was not given" : outcome.ErrorKind switch
    {
        "device-changed" => "The USB stick changed",
        "verify-mismatch" => "The check failed",
        "network" => "The download failed",
        "storage" => "Not enough space",
        "permission" => "Permission was refused",
        _ => "The USB installer was not written",
    };
}

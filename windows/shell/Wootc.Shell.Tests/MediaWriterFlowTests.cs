using Wootc.Shell.Core.MediaWriter;
using Xunit;

namespace Wootc.Shell.Tests;

// The "Write a USB installer" mode end to end over the real helper client
// and a fake helper process: what is selected, what runs, and what the
// person is told.
public sealed class MediaWriterFlowTests : IDisposable
{
    private const string Digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
    private const string Cell = "ghcr.io/tuna-os/bonito:gnome-installer";
    private readonly string cache = Path.Combine(Path.GetTempPath(), $"wootc-media-flow-{Guid.NewGuid():N}");

    private const string Catalog = """{"event":"catalog","snapshotDigest":"sha256:aa","defaultTarget":"yellowfin:gnome:linux/amd64","desktops":[{"id":"gnome","label":"GNOME"}],"bases":[{"id":"yellowfin","label":"AlmaLinux Kitten 10"},{"id":"bonito","label":"Fedora"}],"targets":[{"id":"yellowfin:gnome:linux/amd64","base":"yellowfin","desktop":"gnome","platform":"linux/amd64","edition":"standard","hardware":"generic","image":"ghcr.io/tuna-os/yellowfin:gnome","compressedSize":1},{"id":"bonito:gnome:linux/amd64","base":"bonito","desktop":"gnome","platform":"linux/amd64","edition":"standard","hardware":"generic","image":"ghcr.io/tuna-os/bonito:gnome","compressedSize":1},{"id":"bonito:gnome:linux/amd64/nvidia","base":"bonito","desktop":"gnome","platform":"linux/amd64/nvidia","edition":"nvidia","hardware":"nvidia","image":"ghcr.io/tuna-os/bonito:gnome-nvidia","compressedSize":1},{"id":"yellowfin:gnome:linux/arm64","base":"yellowfin","desktop":"gnome","platform":"linux/arm64","edition":"standard","hardware":"generic","image":"ghcr.io/tuna-os/yellowfin:gnome","compressedSize":1}]}""";
    private const string Stick = """{"event":"drives","drives":[{"id":"usb-SanDisk_Ultra_4C53","path":"\\\\.\\PhysicalDrive2","name":"SanDisk Ultra","sizeBytes":32000000000,"bus":"usb","removable":true,"mounted":["E:\\"],"systemDisk":false}]}""";

    public void Dispose()
    {
        if (Directory.Exists(cache)) Directory.Delete(cache, true);
    }

    // Answers each subcommand like the helper; write reports a verified stick.
    private static FakeHelperLauncher Helper(Func<FakeHelperRun, int?>? overrideRun = null, string drives = Stick) => new(run =>
    {
        if (overrideRun?.Invoke(run) is int code) return Task.FromResult(code);
        switch (run.Subcommand[0])
        {
            case "catalog": run.Emit(Catalog); break;
            case "drives": run.Emit(drives); break;
            case "medium": run.Emit($$"""{"event":"done","path":"staged.img","bytes":2000000000,"sha256":"ab","manifest":"{{Digest}}","verified":true}"""); break;
            case "build": run.Emit("""{"event":"done","path":"staged.iso","bytes":2000000000,"sha256":"ab"}"""); break;
            case "write":
                run.Emit("""{"event":"progress","phase":"verify","current":2,"total":2,"unit":"bytes","message":"Checking"}""");
                run.Emit("""{"event":"done","device":"usb-SanDisk_Ultra_4C53","bytes":2000000000,"verified":true}""");
                break;
            default: return Task.FromResult(2);
        }
        return Task.FromResult(0);
    });

    private MediaWriterFlow Flow(FakeHelperLauncher launcher) =>
        new(new MediaHelperClient("tunaos-media-helper.exe", launcher, Path.Combine(cache, "runs"), pollInterval: TimeSpan.FromMilliseconds(10)), cache, "linux/amd64");

    private static async Task ChooseStickAndWrite(MediaWriterFlow flow)
    {
        flow.SelectDrive("usb-SanDisk_Ultra_4C53");
        flow.Continue();
        Assert.Equal(WriterScreen.Confirm, flow.Screen);
        await flow.WriteAsync();
    }

    [Fact]
    public async Task ALinkThatArrivesBeforeTheCatalogOpensItsCellAndWritesItElevated()
    {
        var launcher = Helper();
        var flow = Flow(launcher);
        flow.OpenLink(LaunchLink.Parse($"bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell={Uri.EscapeDataString(Cell)}&digest={Digest}"));
        Assert.False(flow.LinkRefused);
        await flow.LoadAsync();

        Assert.True(flow.Screen == WriterScreen.Choose, flow.Problem);
        Assert.Equal("bonito:gnome:linux/amd64", flow.SelectedImage!.TargetId);
        Assert.Equal(Cell, flow.SourceCell);
        Assert.Null(flow.SelectedDrive);
        Assert.False(flow.CanContinue);
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Done, flow.Screen);
        Assert.True(flow.Written!.Verified);
        var staged = Path.Combine(cache, "staged.img");
        var medium = launcher.Runs.Single(run => run.Subcommand[0] == "medium");
        Assert.Equal(["medium", "--cell", Cell, "--out", staged], medium.Subcommand);
        Assert.False(medium.Launch.Elevated);
        var write = launcher.Runs.Single(run => run.Subcommand[0] == "write");
        Assert.Equal(["write", "--iso", staged, "--device", "usb-SanDisk_Ultra_4C53"], write.Subcommand);
        Assert.True(write.Launch.Elevated);
        // The drive list never offers the disk that holds the staged image.
        Assert.Equal(["drives", "--exclude", cache], launcher.Runs.First(run => run.Subcommand[0] == "drives").Subcommand);
    }

    [Fact]
    public async Task AStagedImageWhoseManifestDiffersFromTheLinkIsNeverWritten()
    {
        var launcher = Helper(run =>
        {
            if (run.Subcommand[0] != "medium") return null;
            run.Emit("""{"event":"done","path":"staged.img","bytes":1,"sha256":"ab","manifest":"sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff","verified":true}""");
            return 0;
        });
        var flow = Flow(launcher);
        await flow.LoadAsync();
        flow.OpenLink(LaunchLink.Parse($"bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell={Uri.EscapeDataString(Cell)}&digest={Digest}"));
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Failed, flow.Screen);
        Assert.Equal("verify-mismatch", flow.Outcome!.ErrorKind);
        Assert.Contains(Digest, flow.Outcome.Message);
        Assert.DoesNotContain(launcher.Runs, run => run.Subcommand[0] == "write");
    }

    // The package ships no write-medium engine until tacklebox#512 merges.
    // A cell link then fails with the helper's own words, and nothing is
    // built or written in its place.
    [Fact]
    public async Task ACellLinkWithoutTheFetcherShowsTheHelpersErrorAndWritesNothing()
    {
        const string missing = "The installer-image fetcher that comes with this app is missing. Please reinstall Bluefin Media Writer.";
        var launcher = Helper(run =>
        {
            if (run.Subcommand[0] != "medium") return null;
            run.Emit($$"""{"event":"error","kind":"engine","message":"{{missing}}"}""");
            return 1;
        });
        var flow = Flow(launcher);
        await flow.LoadAsync();
        flow.OpenLink(LaunchLink.Parse($"bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell={Uri.EscapeDataString(Cell)}"));
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Failed, flow.Screen);
        Assert.Equal(missing, flow.Outcome!.Message);
        Assert.DoesNotContain(launcher.Runs, run => run.Subcommand[0] is "build" or "write");
    }

    [Fact]
    public async Task WithoutACellTheChosenTargetIsBuilt()
    {
        var launcher = Helper();
        var flow = Flow(launcher);
        await flow.LoadAsync();

        // Only standard, generic images for this PC are listed; the default is selected.
        Assert.Equal(["yellowfin:gnome:linux/amd64", "bonito:gnome:linux/amd64"], flow.Images.Select(image => image.TargetId));
        Assert.Equal("yellowfin:gnome:linux/amd64", flow.SelectedImage!.TargetId);
        Assert.Equal("TunaOS GNOME · based on AlmaLinux Kitten 10", flow.SelectedImage.Label);
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Done, flow.Screen);
        Assert.Equal(["build", "--target", "yellowfin:gnome:linux/amd64", "--out", Path.Combine(cache, "staged.iso")], launcher.Runs.Single(run => run.Subcommand[0] == "build").Subcommand);
    }

    [Fact]
    public async Task ALinkToATargetTheCatalogDoesNotOfferIsRefusedAndSelectsNothing()
    {
        var flow = Flow(Helper());
        await flow.LoadAsync();
        flow.SelectImage("bonito:gnome:linux/amd64");
        flow.OpenLink(LaunchLink.Parse("bluefin-media-writer://build?target=marlin%3Agnome%3Alinux%2Famd64"));

        Assert.True(flow.LinkRefused);
        Assert.Contains("does not offer marlin:gnome:linux/amd64", flow.LinkMessage);
        Assert.Equal("bonito:gnome:linux/amd64", flow.SelectedImage!.TargetId);
    }

    [Fact]
    public async Task AnyCatalogTargetCanBeLinkedEvenOneTheListDoesNotShow()
    {
        var flow = Flow(Helper());
        await flow.LoadAsync();
        flow.OpenLink(LaunchLink.FromArguments(["--target", "bonito:gnome:linux/amd64/nvidia"])!);

        Assert.False(flow.LinkRefused);
        Assert.Equal("bonito:gnome:linux/amd64/nvidia", flow.SelectedImage!.TargetId);
        Assert.Contains(flow.Images, image => image.TargetId == "bonito:gnome:linux/amd64/nvidia");
    }

    [Fact]
    public async Task ACellOutsideTheTargetsRegistryIsRefusedAndSelectsNothing()
    {
        var flow = Flow(Helper());
        await flow.LoadAsync();
        flow.SelectImage("bonito:gnome:linux/amd64");
        flow.OpenLink(LaunchLink.Parse(
            "bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell=registry.example.net%2Fsomeone%2Felse%3Alatest"));

        Assert.True(flow.LinkRefused);
        Assert.Contains("outside the registry and organization", flow.LinkMessage);
        Assert.Equal("bonito:gnome:linux/amd64", flow.SelectedImage!.TargetId);
        Assert.Equal("", flow.SourceCell);
    }

    [Fact]
    public async Task ALinkWhileAWriteRunsIsRefused()
    {
        var writing = new TaskCompletionSource();
        var release = new TaskCompletionSource();
        var launcher = new FakeHelperLauncher(async run =>
        {
            switch (run.Subcommand[0])
            {
                case "catalog": run.Emit(Catalog); return 0;
                case "drives": run.Emit(Stick); return 0;
                case "build": run.Emit("""{"event":"done","path":"staged.iso","bytes":1,"sha256":"ab"}"""); return 0;
            }
            writing.TrySetResult();
            await release.Task;
            run.Emit("""{"event":"done","device":"usb-SanDisk_Ultra_4C53","bytes":1,"verified":true}""");
            return 0;
        });
        var flow = Flow(launcher);
        await flow.LoadAsync();
        flow.SelectDrive("usb-SanDisk_Ultra_4C53");
        flow.Continue();
        var write = flow.WriteAsync();
        await writing.Task.WaitAsync(TimeSpan.FromSeconds(10));
        flow.OpenLink(LaunchLink.Parse("bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64"));

        Assert.True(flow.LinkRefused);
        Assert.Equal(WriterScreen.Working, flow.Screen);
        Assert.Equal("yellowfin:gnome:linux/amd64", flow.SelectedImage!.TargetId);
        release.SetResult();
        await write;
        Assert.Equal(WriterScreen.Done, flow.Screen);
    }

    [Fact]
    public async Task AStickThatIsGoneAfterARefreshIsNoLongerSelected()
    {
        string drives = Stick;
        var flow = Flow(Helper(run =>
        {
            if (run.Subcommand[0] != "drives") return null;
            run.Emit(drives);
            return 0;
        }));
        await flow.LoadAsync();
        flow.SelectDrive("usb-SanDisk_Ultra_4C53");
        Assert.True(flow.CanContinue);
        drives = """{"event":"drives","drives":[]}""";
        await flow.RefreshDrivesAsync();

        Assert.Null(flow.SelectedDrive);
        Assert.False(flow.CanContinue);
    }

    [Fact]
    public async Task AWriteTheHelperDidNotVerifyIsNotDone()
    {
        var flow = Flow(Helper(run =>
        {
            if (run.Subcommand[0] != "write") return null;
            run.Emit("""{"event":"done","device":"usb-SanDisk_Ultra_4C53","bytes":1,"verified":false}""");
            return 0;
        }));
        await flow.LoadAsync();
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Failed, flow.Screen);
        Assert.Equal("verify-mismatch", flow.Outcome!.ErrorKind);
    }

    [Fact]
    public async Task ADeviceChangedRefusalReachesTheFailureScreen()
    {
        var flow = Flow(Helper(run =>
        {
            if (run.Subcommand[0] != "write") return null;
            run.Emit("""{"event":"error","kind":"device-changed","message":"The USB stick changed since it was chosen."}""");
            return 1;
        }));
        await flow.LoadAsync();
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Failed, flow.Screen);
        Assert.Equal("The USB stick changed", MediaWriterText.FailureTitle(flow.Outcome!));
        Assert.Equal("The USB stick changed since it was chosen.", flow.Outcome!.Message);
    }

    [Fact]
    public async Task CancellingDuringTheDownloadEndsCancelledWithoutAWrite()
    {
        var launcher = new FakeHelperLauncher(async run =>
        {
            switch (run.Subcommand[0])
            {
                case "catalog": run.Emit(Catalog); return 0;
                case "drives": run.Emit(Stick); return 0;
            }
            run.Emit("""{"event":"progress","phase":"download","current":1,"total":10,"unit":"bytes","message":"Downloading"}""");
            return await run.WaitForCancelFileAsync(TimeSpan.FromSeconds(5)) ? 130 : 0;
        });
        var flow = Flow(launcher);
        await flow.LoadAsync();
        flow.Changed += () => { if (flow.ProgressFraction == 0.1) flow.Cancel(); };
        await ChooseStickAndWrite(flow);

        Assert.Equal(WriterScreen.Cancelled, flow.Screen);
        Assert.DoesNotContain(launcher.Runs, run => run.Subcommand[0] == "write");
    }

    [Fact]
    public async Task AFailedCatalogReadCanBeRetried()
    {
        bool offline = true;
        var flow = Flow(Helper(run =>
        {
            if (run.Subcommand[0] != "catalog" || !offline) return null;
            run.Emit("""{"event":"error","kind":"network","message":"Could not load the list of images."}""");
            return 1;
        }));
        await flow.LoadAsync();
        Assert.Equal(WriterScreen.CatalogFailed, flow.Screen);
        Assert.Contains("Could not load the list of images.", flow.Problem);
        offline = false;
        await flow.LoadAsync();
        Assert.Equal(WriterScreen.Choose, flow.Screen);
    }
}

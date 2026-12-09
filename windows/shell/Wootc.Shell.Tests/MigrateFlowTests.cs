using Wootc.Shell.Core;
using Wootc.Shell.Engine;
using Xunit;

namespace Wootc.Shell.Tests;

public sealed class MigrateFlowTests
{
    private const string StorageId = "observed-volume-identity";
    private static readonly Branding Brand = new() { ProductName = "Fixture Installer", Name = "Fixture OS" };

    private static ConfigurationImage Image(string id, string status, bool admitted = true) =>
        new(id, id.ToUpperInvariant(), $"ghcr.io/fixture/{id}:latest", status, admitted, admitted ? "" : "Not offered on this PC.", false, "", false, "GNOME", "Fixture base");

    private static ConsumerConfiguration Model(params ConfigurationImage[] images)
    {
        var model = new ConsumerConfiguration("wootc");
        model.ApplyCatalogue(new(1, "wootc", "embedded", new string('a', 64), images, "alpha", false,
            new ConfigurationDefaults(40, "none", "auto", false, false),
            new[] { new ConfigurationStorage(StorageId, "D", "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "0123456789abcdef", 128L << 30, 100) },
            new ConfigurationApp[] { new("org.gimp.GIMP", "GIMP", "GIMP 2.10"), new("org.inkscape.Inkscape", "Inkscape", "Inkscape 1.4") }));
        return model;
    }

    private static MigrateView View(ConnectionState connection = ConnectionState.Ready, StartupRoute route = StartupRoute.Assessment,
        bool configured = true, InstallGateState gate = InstallGateState.Idle, bool progress = false, MigratePage requested = MigratePage.System) =>
        new(connection, route, configured, gate, progress, requested);

    [Fact]
    public void TheStatusPageShowsUntilTheListOfSystemsIsRead()
    {
        foreach (var state in Enum.GetValues<ConnectionState>().Where(state => state != ConnectionState.Ready))
            Assert.Equal(MigratePage.Status, MigrateFlow.Page(View(connection: state, requested: MigratePage.Review)));
        Assert.Equal(MigratePage.Status, MigrateFlow.Page(View(configured: false)));
        Assert.Equal(MigratePage.System, MigrateFlow.Page(View()));
    }

    [Fact]
    public void NextAndBackChooseTheFormPage()
    {
        Assert.Equal(MigratePage.Account, MigrateFlow.Page(View(requested: MigratePage.Account)));
        Assert.Equal(MigratePage.Review, MigrateFlow.Page(View(requested: MigratePage.Review)));
        // Pages that only the install or the route select fall back to the first step.
        Assert.Equal(MigratePage.System, MigrateFlow.Page(View(requested: MigratePage.Done)));
        Assert.Equal(MigratePage.System, MigrateFlow.Page(View(requested: MigratePage.Manage)));
    }

    [Fact]
    public void TheInstallOfThisSessionKeepsItsPagesWithoutTheStartupConnection()
    {
        foreach (var gate in new[] { InstallGateState.Confirming, InstallGateState.Started, InstallGateState.Cancelling, InstallGateState.Failed })
            Assert.Equal(MigratePage.Progress, MigrateFlow.Page(View(connection: ConnectionState.Offline, gate: gate, progress: true)));
        foreach (var gate in new[] { InstallGateState.Finished, InstallGateState.Restarting })
            Assert.Equal(MigratePage.Done, MigrateFlow.Page(View(connection: ConnectionState.Offline, gate: gate, progress: true)));
        // Without progress events the review page shows the gate's state.
        Assert.Equal(MigratePage.Review, MigrateFlow.Page(View(gate: InstallGateState.Failed, requested: MigratePage.Review)));
        Assert.Equal(MigratePage.Review, MigrateFlow.Page(View(gate: InstallGateState.Cancelled, progress: true, requested: MigratePage.Review)));
    }

    [Fact]
    public void AnExistingInstallationOpensManageUntilReinstallReadsTheSystems()
    {
        foreach (var route in new[] { StartupRoute.Manage, StartupRoute.Recovery, StartupRoute.Interrupted, StartupRoute.Progress })
        {
            Assert.Equal(MigratePage.Manage, MigrateFlow.Page(View(route: route, configured: false)));
            Assert.Equal(MigratePage.System, MigrateFlow.Page(View(route: route)));
            Assert.Equal(MigratePage.Manage, MigrateFlow.Page(View(route: route, requested: MigratePage.Manage)));
        }
    }

    [Fact]
    public void TheStatusPageSaysWhatHappensAndOffersTheRightRetry()
    {
        var offline = MigrateFlow.Status(ConnectionState.Offline, null, false);
        Assert.Equal((MigrateRetry.Connect, "Check this PC", false), (offline.Retry, offline.RetryLabel, offline.Busy));
        var asking = MigrateFlow.Status(ConnectionState.RequestingPermission, null, false);
        Assert.Equal((MigrateRetry.None, true), (asking.Retry, asking.Busy));
        var declined = MigrateFlow.Status(ConnectionState.PermissionDeclined, "Ask an administrator, then retry.", false);
        Assert.Equal(("Ask an administrator, then retry.", MigrateRetry.Connect, "Try again"), (declined.Body, declined.Retry, declined.RetryLabel));
        Assert.Contains("choose Yes", MigrateFlow.Status(ConnectionState.PermissionDeclined, null, false).Body);
        Assert.Equal(MigrateRetry.Connect, MigrateFlow.Status(ConnectionState.Unavailable, "The engine exited.", false).Retry);
        Assert.Equal(MigrateRetry.None, MigrateFlow.Status(ConnectionState.DisconnectPending, null, false).Retry);
        var reading = MigrateFlow.Status(ConnectionState.Ready, null, false);
        Assert.Equal((MigrateRetry.None, true), (reading.Retry, reading.Busy));
        var failed = MigrateFlow.Status(ConnectionState.Ready, null, true);
        Assert.Equal((MigrateRetry.ReadConfiguration, false), (failed.Retry, failed.Busy));
        Assert.Contains("Details", failed.Body);
    }

    [Fact]
    public void StableSystemsComeFirstInTheEngineOrder()
    {
        var ordered = MigrateFlow.Ordered(new[] { Image("a", "experimental"), Image("b", "green"), Image("c", "experimental"), Image("d", "green") });
        Assert.Equal(new[] { "b", "d", "a", "c" }, ordered.Select(image => image.Id));
        Assert.Equal("B", MigrateFlow.ImageTitle(ordered[0]));
        Assert.Equal("GNOME, based on Fixture base · Stable", MigrateFlow.ImageDetail(ordered[0]));
        Assert.Equal("GNOME, based on Fixture base · Experimental", MigrateFlow.ImageDetail(ordered[2]));
        Assert.Equal("Stable", MigrateFlow.ImageDetail(ordered[0] with { Base = "", DesktopName = "" }));
        Assert.Equal("E, GNOME, based on Fixture base · Stable. Not offered on this PC.", MigrateFlow.ImageName(Image("e", "green", admitted: false)));
    }

    [Fact]
    public void TunaOSImagesNameTheDesktopFirstAndOtherProductsTheirName()
    {
        var bonito = Image("bonito", "green") with { Name = "Bonito", ImageRef = "ghcr.io/tuna-os/bonito:gnome", Base = "Fedora 44" };
        Assert.Equal("TunaOS GNOME", MigrateFlow.ImageTitle(bonito));
        Assert.Equal("Based on Fedora 44", MigrateFlow.ImageSubtitle(bonito));
        Assert.Equal("Based on Fedora 44 · Stable", MigrateFlow.ImageDetail(bonito));
        Assert.Equal("TunaOS GNOME — Based on Fedora 44", InstallProgressText.Subtitle(bonito));
        Assert.Contains("TunaOS GNOME", InstallProgressText.DoneBody(bonito, Brand));
        Assert.Equal(("TunaOS Bonito", "Based on Fedora 44"), (MigrateFlow.ImageTitle(bonito with { DesktopName = "" }), MigrateFlow.ImageSubtitle(bonito with { DesktopName = "" })));
        // The code name is small print only, never in the title or the subtitle.
        Assert.Contains("Bonito", MigrateFlow.ImageCodeName(bonito));
        Assert.Equal("", MigrateFlow.ImageCodeName(bonito with { DesktopName = "" }));
        // Two TunaOS images with one desktop: the short base tells them apart.
        var shared = bonito with { Distinguisher = "Fedora" };
        Assert.Equal("TunaOS GNOME (Fedora base)", MigrateFlow.ImageTitle(shared));
        Assert.Equal("Based on Fedora 44", MigrateFlow.ImageSubtitle(shared));

        var bluefin = Image("bluefin", "green") with { Name = "Bluefin", ImageRef = "ghcr.io/projectbluefin/bluefin:stable", Base = "Universal Blue (Fedora)" };
        Assert.Equal("Bluefin", MigrateFlow.ImageTitle(bluefin));
        Assert.Equal("GNOME, based on Universal Blue (Fedora)", MigrateFlow.ImageSubtitle(bluefin));
        Assert.Equal("Based on Universal Blue (Fedora)", MigrateFlow.ImageSubtitle(bluefin with { DesktopName = "" }));
        Assert.Equal("GNOME", MigrateFlow.ImageSubtitle(bluefin with { Base = "" }));
        Assert.Equal("", MigrateFlow.ImageCodeName(bluefin));
    }

    [Fact]
    public void NextOnTheSystemPageNeedsAnOfferedSystem()
    {
        var model = Model(Image("a", "green"), Image("b", "green", admitted: false));
        Assert.Equal("Choose a system.", MigrateFlow.SystemProblem(model));
        Assert.True(model.SelectImage("b"));
        Assert.Equal("Not offered on this PC.", MigrateFlow.SystemProblem(model));
        Assert.True(model.SelectImage("a"));
        Assert.Equal("", MigrateFlow.SystemProblem(model));
    }

    [Fact]
    public void TheReviewStatesThePlanInPlainWords()
    {
        var model = Model(Image("a", "green"));
        Assert.True(model.SelectImage("a"));
        Assert.True(model.SelectStorage(StorageId));
        model.Username = "maria";
        model.DiskSizeGb = 64;
        Assert.Equal(new[]
        {
            "The app installs A beside Windows.",
            "Your user name is maria.",
            "Linux gets a 64 GB disk on drive D:.",
            "The Linux disk is not encrypted.",
            "The app installs 2 apps from Flathub: GIMP, Inkscape.",
            "Windows and your files stay on this PC.",
        }, MigrateFlow.Review(model));
        model.Hostname = "maria-pc";
        model.Encryption = "luks-passphrase";
        model.WindowsLook = true;
        model.SelectApp("org.inkscape.Inkscape", false);
        var lines = MigrateFlow.Review(model);
        Assert.Contains("The computer name is maria-pc.", lines);
        Assert.Contains("A passphrase protects the Linux disk.", lines);
        Assert.Contains("Linux uses a familiar Windows appearance.", lines);
        Assert.Contains("The app installs 1 app from Flathub: GIMP.", lines);
        model.SelectApp("org.gimp.GIMP", false);
        Assert.DoesNotContain(MigrateFlow.Review(model), line => line.Contains("Flathub"));
    }

    [Fact]
    public void TheDonePageNamesTheWayBackToWindows()
    {
        Assert.Equal("Windows stays the default system. To remove Fixture OS later, start Windows, open Fixture Installer and choose Uninstall Fixture OS.",
            MigrateFlow.WayBack(Brand));
        Assert.Equal("Restart now", InstallProgressText.RebootNow);
        Assert.Equal("Restart later", InstallProgressText.RebootLater);
        Assert.Contains("Choose Restart now", InstallProgressText.DoneBody(null, Brand));
    }

    [Fact]
    public void FormPagesNameTheirStep()
    {
        Assert.Equal(("Step 1 of 3", "Choose a system"), (MigrateFlow.Step(MigratePage.System), MigrateFlow.Title(MigratePage.System)));
        Assert.Equal(("Step 2 of 3", "Your account and disk"), (MigrateFlow.Step(MigratePage.Account), MigrateFlow.Title(MigratePage.Account)));
        Assert.Equal(("Step 3 of 3", "Check and confirm"), (MigrateFlow.Step(MigratePage.Review), MigrateFlow.Title(MigratePage.Review)));
        Assert.Equal("", MigrateFlow.Step(MigratePage.Progress));
        Assert.Contains("changes nothing until you confirm", MigrateFlow.Intro);
        Assert.NotEqual("", MigrateFlow.ManageNote(StartupRoute.Progress));
        Assert.Equal("", MigrateFlow.ManageNote(StartupRoute.Manage));
    }

    // The review names the choice to replace Windows with one more line, and
    // the account page explains it. No sentence is pinned here.
    [Fact]
    public void TheReviewNamesTheChoiceToReplaceWindows()
    {
        var model = Model(Image("a", "green"));
        Assert.True(model.SelectImage("a"));
        Assert.True(model.SelectStorage(StorageId));
        model.Username = "maria";
        model.DiskSizeGb = 64;
        var beside = MigrateFlow.Review(model);
        model.ReplaceWindows = true;
        var replace = MigrateFlow.Review(model);
        Assert.Equal(beside.Count + 1, replace.Count);
        var added = Assert.Single(replace.Except(beside));
        Assert.Contains("65", added);
        Assert.NotEqual("", MigrateFlow.ReplaceWindowsChoice);
        Assert.NotEqual("", MigrateFlow.ReplaceWindowsDetail);
        Assert.DoesNotContain("partition", MigrateFlow.ReplaceWindowsDetail, StringComparison.OrdinalIgnoreCase);
    }
}

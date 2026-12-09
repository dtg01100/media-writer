using Wootc.Shell.Core.MediaWriter;
using Xunit;

namespace Wootc.Shell.Tests;

// helper/PROTOCOL.md "Opening the app on a target": the links the website
// opens, and the ones the app must refuse with nothing selected.
public sealed class LaunchLinkTests
{
    private const string HexDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
    private const string Digest = "sha256:" + HexDigest;

    [Theory]
    [InlineData("bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64", "yellowfin:gnome:linux/amd64")]
    [InlineData("bluefin-media-writer://build?target=yellowfin:gnome:linux/amd64", "yellowfin:gnome:linux/amd64")]
    [InlineData("bluefin-media-writer://build/?target=bonito%3Agnome%3Alinux%2Famd64", "bonito:gnome:linux/amd64")]
    [InlineData("BLUEFIN-MEDIA-WRITER://BUILD?target=bonito%3Akde%3Alinux%2Farm64", "bonito:kde:linux/arm64")]
    [InlineData("bluefin-media-writer://build?target=albacore%3Agnome-asahi%3Alinux%2Farm64%2Fv8", "albacore:gnome-asahi:linux/arm64/v8")]
    [InlineData("bluefin-media-writer://build?utm_source=site&target=yellowfin%3Agnome%3Alinux%2Famd64", "yellowfin:gnome:linux/amd64")]
    public void BuildLinksOpenTheirTarget(string link, string target)
    {
        var parsed = LaunchLink.Parse(link);
        Assert.Null(parsed.Refusal);
        Assert.Equal(new LaunchRequest(target), parsed.Request);
    }

    [Fact]
    public void ACellLinkCarriesItsCellAndDigest()
    {
        var parsed = LaunchLink.Parse($"bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell=ghcr.io%2Ftuna-os%2Fbonito%3Agnome-installer&digest={Uri.EscapeDataString(Digest)}");
        Assert.Equal(new LaunchRequest("bonito:gnome:linux/amd64", "ghcr.io/tuna-os/bonito:gnome-installer", Digest), parsed.Request);
        var cellOnly = LaunchLink.Parse("bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell=ghcr.io%2Ftuna-os%2Fbonito%3Agnome-installer");
        Assert.Equal(new LaunchRequest("bonito:gnome:linux/amd64", "ghcr.io/tuna-os/bonito:gnome-installer"), cellOnly.Request);
    }

    [Theory]
    [InlineData("https://projectbluefin.io/build?target=yellowfin%3Agnome%3Alinux%2Famd64")]
    [InlineData("bluefin-media-writer:build?target=yellowfin%3Agnome%3Alinux%2Famd64")]
    [InlineData("bluefin-media-writer://write?target=yellowfin%3Agnome%3Alinux%2Famd64")]
    [InlineData("bluefin-media-writer://build/extra?target=yellowfin%3Agnome%3Alinux%2Famd64")]
    [InlineData("bluefin-media-writer://build")]
    [InlineData("bluefin-media-writer://build?target=")]
    [InlineData("bluefin-media-writer://build?cell=ghcr.io%2Fx")]
    [InlineData("bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64&target=bonito%3Agnome%3Alinux%2Famd64")]
    public void AnythingButOneTargetOnBuildIsRefused(string link)
    {
        var parsed = LaunchLink.Parse(link);
        Assert.Null(parsed.Request);
        Assert.Equal(LaunchLink.NotABuildLink, parsed.Refusal);
    }

    [Theory]
    [InlineData("Yellowfin:gnome:linux/amd64")]
    [InlineData("yellowfin:gnome")]
    [InlineData("yellowfin:gnome:linux")]
    [InlineData("yellowfin:gnome:linux/amd64/v8/extra")]
    [InlineData("yellowfin:gnome:linux/amd64/")]
    [InlineData("yellow fin:gnome:linux/amd64")]
    [InlineData("yellowfin:gnome:linux/amd64;calc.exe")]
    public void IdsNotShapedLikeCatalogTargetsAreRefused(string id)
    {
        var link = LaunchLink.Parse($"bluefin-media-writer://build?target={Uri.EscapeDataString(id)}");
        Assert.Null(link.Request);
        Assert.Equal(LaunchLink.BadTarget(id), link.Refusal);
        Assert.Null(LaunchLink.FromArguments(["--target", id])!.Request);
    }

    [Theory]
    [InlineData("&cell=a&cell=b", LaunchLink.BadCell)]
    [InlineData("&cell=a&digest=" + Digest + "&digest=" + Digest, LaunchLink.BadCell)]
    [InlineData("&cell=", LaunchLink.BadCell)]
    [InlineData("&digest=" + Digest, LaunchLink.BadDigest)]
    [InlineData("&cell=a&digest=sha256:0123", LaunchLink.BadDigest)]
    [InlineData("&cell=a&digest=sha512:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", LaunchLink.BadDigest)]
    [InlineData("&cell=a&digest=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", LaunchLink.BadDigest)]
    [InlineData("&cell=%2Ftmp%2Ffake-cell", LaunchLink.BadCell)]
    [InlineData("&cell=--force-overwrite", LaunchLink.BadCell)]
    [InlineData("&cell=..%2Finstaller%3Alatest", LaunchLink.BadCell)]
    [InlineData("&cell=ghcr.io%2Ftuna-os%2Fexample-installer", LaunchLink.BadCell)]
    public void CellLinksAddTheirRefusals(string query, string refusal)
    {
        var parsed = LaunchLink.Parse("bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64" + query);
        Assert.Null(parsed.Request);
        Assert.Equal(refusal, parsed.Refusal);
    }

    [Theory]
    [InlineData("ghcr.io/tuna-os/installer-medium:bonito-gnome", true)]
    [InlineData("ghcr.io/tuna-os/installer-medium@sha256:" + HexDigest, true)]
    [InlineData("registry.example.net:5000/someone/else:stable", true)]
    [InlineData("ghcr.io/x:y", true)]
    [InlineData("", false)]
    [InlineData("a", false)]
    [InlineData("/tmp/fake-cell", false)]
    [InlineData("--force-overwrite", false)]
    [InlineData("../installer:latest", false)]
    [InlineData("ghcr.io/tuna-os/example-installer", false)]
    [InlineData("GHCR.IO/tuna-os/x:y", false)]
    public void ACellMustBeARegistryReference(string cell, bool valid)
    {
        var parsed = LaunchLink.Parse($"bluefin-media-writer://build?target=bonito%3Agnome%3Alinux%2Famd64&cell={Uri.EscapeDataString(cell)}");
        Assert.Equal(valid, parsed.Request is not null);
    }

    [Fact]
    public void ACellMustSitUnderTheTargetsImageNamespace()
    {
        const string image = "ghcr.io/tuna-os/yellowfin:gnome";
        Assert.True(LaunchLink.CellInNamespace("ghcr.io/tuna-os/installer:stable", image));
        Assert.False(LaunchLink.CellInNamespace("ghcr.io/someone/else:stable", image));
        Assert.False(LaunchLink.CellInNamespace("registry.example.net/tuna-os/else:stable", image));
        Assert.False(LaunchLink.CellInNamespace("ghcr.io/tuna-os-evil/else:stable", image));
        Assert.False(LaunchLink.CellInNamespace("ghcr.io/tuna-os/else:stable", null));
        Assert.False(LaunchLink.CellInNamespace("ghcr.io/tuna-os/else:stable", "yellowfin:gnome"));
    }

    [Fact]
    public void ArgumentsCarryALinkOrATarget()
    {
        // The setup's shell\open\command passes the link as the only argument.
        Assert.Equal("yellowfin:gnome:linux/amd64", LaunchLink.FromArguments(["bluefin-media-writer://build?target=yellowfin%3Agnome%3Alinux%2Famd64"])!.Request!.TargetId);
        Assert.Equal("bonito:gnome:linux/amd64", LaunchLink.FromArguments(["--target", "bonito:gnome:linux/amd64"])!.Request!.TargetId);
        Assert.Equal("bonito:gnome:linux/amd64", LaunchLink.FromArguments(["--target=bonito:gnome:linux/amd64"])!.Request!.TargetId);
        Assert.NotNull(LaunchLink.FromArguments(["--target"])!.Refusal);
        Assert.NotNull(LaunchLink.FromArguments(["bluefin-media-writer://open"])!.Refusal);
        Assert.Null(LaunchLink.FromArguments([]));
        Assert.Null(LaunchLink.FromArguments(["--unrelated"]));
    }
}

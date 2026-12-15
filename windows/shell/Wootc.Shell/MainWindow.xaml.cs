using System.Text.Json;
using Microsoft.UI;
using Microsoft.UI.Composition.SystemBackdrops;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Xaml;
using Microsoft.UI.Xaml.Automation;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Controls;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Media.Imaging;
using Wootc.Shell.Engine;
using Wootc.Shell.Core;
using Wootc.Shell.Core.MediaWriter;
using Wootc.Shell.Native;

namespace Wootc.Shell;

public sealed partial class MainWindow : Window, IE2EDriveView
{
    private readonly StartupController controller;
    private readonly IBrandedEngineConnector connector;
    private readonly Branding brand;
    private InstallGate? installGate;
    private MaintenanceGate? maintenanceGate;
    private VMGate? vmGate;
    private string configurationBrandId = "";
    private IReadOnlyList<StepDefinition> configurationSteps = Array.Empty<StepDefinition>();
    private ConsumerConfiguration? configuration;
    private bool updatingConfiguration;
    // Why the last configuration read failed, for the window and the drive
    // report; null while a read is pending or after one succeeded.
    private string? configurationError;
    // The image and drive whose install space is being read, if any.
    private (string ImageRef, string Drive)? installSpaceRequested;
    private long configurationGeneration;
    private CancellationTokenSource? configurationRead;
    private bool closing;
    private readonly bool observeFixtureInput = Environment.GetEnvironmentVariable("WOOTC_NATIVE_PREVIEW_INPUT_OBSERVATION") == "1";
    private int passwordChanges, confirmationChanges;
    // E2E drive mode (WOOTC_E2E_DRIVE=1), the counterpart of the Wails
    // frontend's startE2EDrive. The engine answers the drive channel only when
    // its own environment enables it too.
    private readonly bool driveMode = Environment.GetEnvironmentVariable("WOOTC_E2E_DRIVE") == "1";
    private E2EDriveLoop? drive;
    private DispatcherQueueTimer? driveTimer;
    private bool driveTicking, driveConnectRequested;
    // Refreshes the plan check's elapsed time once a second while it runs.
    private DispatcherQueueTimer? checkTimer;
    // The "Write a USB installer" mode; its helper runs only once the mode is shown.
    private readonly MediaWriterFlow writer;
    // Machine policy, read once at start. The shell only presents it; the
    // engine reads and enforces the same policy on its own.
    private readonly OrganizationPolicy policy;
    private readonly ModeDecision modes;
    // The step the person went to with Next or Back; MigrateFlow.Page
    // decides which page shows.
    private MigratePage requestedPage = MigratePage.System;
    private MigratePage? shownPage;
    // The automatic startup read: once, when "Move this PC" first shows.
    private Task? startupRead;
    private bool loaded;

    public MainWindow()
    {
        InitializeComponent();
        // Mica where Windows supports it (Windows 11). Older Windows keeps
        // the plain theme background; Mica is never a prerequisite.
        if (MicaController.IsSupported()) SystemBackdrop = new MicaBackdrop();
        AppsDisclosure.Text = ConsumerConfiguration.AppsDisclosure;
        PreviewStatus.Text = MigrateFlow.Intro;
        SystemIntro.Text = MigrateFlow.SystemIntro;
        AccountIntro.Text = MigrateFlow.AccountIntro;
        LinuxReplaceWindows.Content = MigrateFlow.ReplaceWindowsChoice;
        AutomationProperties.SetName(LinuxReplaceWindows, MigrateFlow.ReplaceWindowsChoice);
        LinuxReplaceWindowsDetail.Text = MigrateFlow.ReplaceWindowsDetail;
        foreach (var (step, title, page) in new[] { (SystemStep, SystemTitle, MigratePage.System), (AccountStep, AccountTitle, MigratePage.Account), (ReviewStep, ReviewTitle, MigratePage.Review) })
        { step.Text = MigrateFlow.Step(page); title.Text = MigrateFlow.Title(page); }
        SystemNextButton.Content = MigrateFlow.Next;
        PrepareInstallButton.Content = MigrateFlow.Next;
        foreach (var back in new[] { SystemBackButton, AccountBackButton, ReviewBackButton }) back.Content = MigrateFlow.Back;
        RecheckButton.Content = MigrateFlow.CheckAgain;
        RebootLaterButton.Content = InstallProgressText.RebootLater;
        RebootNowButton.Content = InstallProgressText.RebootNow;
        // A focused engine action in the Details area scrolls into view, for
        // a keyboard user and for UI Automation focus alike.
        foreach (var action in new[] { ConnectButton, DisconnectButton, ConfigurationButton })
            action.GotFocus += (_, _) => action.StartBringIntoView(new BringIntoViewOptions { AnimationDesired = false });
        if (observeFixtureInput)
        {
            Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(LinuxPassword,"InputChangeSequence:0");
            Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(LinuxPasswordConfirmation,"InputChangeSequence:0");
        }
        // Local branding is available before any elevation or engine connection.
        string path = Path.Combine(AppContext.BaseDirectory, "Branding", "brand.json");
        string brandJson = File.ReadAllText(path);
        brand = JsonSerializer.Deserialize<Branding>(brandJson)
            ?? throw new InvalidDataException("Preview branding is missing");
        if (string.IsNullOrWhiteSpace(brand.ProductName) || string.IsNullOrWhiteSpace(brand.Name))
            throw new InvalidDataException("Preview branding has no product or distribution identity");
        WindowsReturnStatus.Visibility = OperatingSystem.IsWindows() ? Visibility.Visible : Visibility.Collapsed;
        Title = $"{brand.ProductName} — Preview";
        ProductName.Text = brand.ProductName;
        DistributionName.Text = brand.Name;
        var brandTheme = BrandTheme.From(brand);
        ApplyBrand(brand, brandTheme);
        // The system setting can change while the window is open. A desktop
        // app has no CoreWindow, so AccessibilitySettings.HighContrastChanged
        // throws on subscribe (0x80070490); UISettings.ColorValuesChanged is
        // raised when high contrast turns on or off and works without one.
        uiSettings.ColorValuesChanged += (_, _) => DispatcherQueue.TryEnqueue(() => { if (!closing) { ResetPalette(); ApplyBrand(brand, brandTheme); } });
        writer = CreateWriter();
        policy = RegistryPolicySource.ReadMachinePolicy(OrganizationPolicy.PolicyKey(brandJson));
        // A bluefin-media-writer:// link (the setup registers the scheme and
        // passes the link as the only argument) or --target opens the writer,
        // unless policy turns that mode off.
        modes = ModeDecision.Decide(policy, LaunchLink.FromArguments(Environment.GetCommandLineArgs().Skip(1).ToArray()));
#if NATIVE_GALLERY
        // Screen gallery build: recorded engine answers, no engine process.
        connector = Wootc.Shell.Gallery.GalleryConnector.FromEnvironment(AppContext.BaseDirectory);
        Title += " — Screen gallery (recorded fixtures)";
#else
        connector = new NativeEngineConnector(AppContext.BaseDirectory, diagnostic =>
            DispatcherQueue.TryEnqueue(() => { if (!closing && diagnostic.IsCurrent()) Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(ConnectionStatus, diagnostic.Projection); }));
#endif
        controller = new StartupController(brand, connector);
        InstallButton.Content = InstallDisclosure.ActionLabel(brand) + "…";
        ShowPolicy();
        ModeChoice.SelectedIndex = modes.Initial == ShellMode.Write ? 1 : 0;
        ModeChoice.SelectionChanged += (_, _) => ShowMode();
        if (modes.Launch is { } launch) writer.OpenLink(launch);
        ShowMode();
        // The startup read starts once the window shows, so the Windows
        // permission prompt never comes before the window.
        RootScroll.Loaded += (_, _) => { loaded = true; ShowMode(); };
#if !NATIVE_GALLERY
        if (driveMode) StartDrive();
#endif
        // Closing the window disconnects both sessions; the engine treats that
        // as a cancellation request for any running install.
        Closed += async (_, _) => { closing=true; writer.Cancel(); driveTimer?.Stop(); checkTimer?.Stop(); InvalidateConfigurationRead(); if (installGate is not null) await installGate.DisposeAsync(); if (maintenanceGate is not null) await maintenanceGate.DisposeAsync(); if (vmGate is not null) await vmGate.DisposeAsync(); await controller.DisposeAsync(); };
    }

    // The helper and its write-medium engine sit beside the shell; staged
    // images and the helper's event files go to the user's cache.
    private static MediaWriterFlow CreateWriter()
    {
        string cache = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "Bluefin Media Writer");
        var helper = new MediaHelperClient(Path.Combine(AppContext.BaseDirectory, MediaHelperClient.HelperFileName), new SystemHelperProcessLauncher(), Path.Combine(cache, "runs"));
        return new MediaWriterFlow(helper, cache, MediaWriterFlow.HostPlatform());
    }

    private bool MigrateShown => modes.Initial != ShellMode.TurnedOff && ModeChoice.SelectedIndex != 1;

    private void ShowMode()
    {
        bool turnedOff = modes.Initial == ShellMode.TurnedOff;
        bool write = !turnedOff && ModeChoice.SelectedIndex == 1;
        MigratePanel.Visibility = turnedOff || write ? Visibility.Collapsed : Visibility.Visible;
        WriterView.Visibility = write ? Visibility.Visible : Visibility.Collapsed;
        if (write) WriterView.Start(writer);
        // The status reads by itself; the person does not start it.
        if (loaded && MigrateShown && modes.MigrateAvailable) _ = EnsureStartupReadAsync();
        RenderPage();
    }

    private Task EnsureStartupReadAsync() => startupRead ??= ConnectAsync();

    // A mode that policy turns off stays on screen, disabled, with the reason.
    // With both off, the window says the organization turned off the app.
    private void ShowPolicy()
    {
        ShowModeChoice(MigrateModeChoice, MediaWriterText.MigrateMode(brand.Name), modes.MigrateAvailable);
        ShowModeChoice(WriteModeChoice, MediaWriterText.WriteMode, modes.WriteAvailable);
        PolicyNotice.Message = PolicyText.Managed;
        PolicyNotice.IsOpen = policy.IsManaged;
        PolicyLinkRefusal.Message = modes.LinkRefusal;
        PolicyLinkRefusal.IsOpen = modes.LinkRefusal.Length != 0;
        bool turnedOff = modes.Initial == ShellMode.TurnedOff;
        PolicyTurnedOff.Text = turnedOff ? PolicyText.AppTurnedOff(brand.ProductName) : "";
        PolicyTurnedOff.Visibility = turnedOff ? Visibility.Visible : Visibility.Collapsed;
        ModeChoice.Visibility = turnedOff ? Visibility.Collapsed : Visibility.Visible;
    }

    private static void ShowModeChoice(RadioButton choice, string label, bool available)
    {
        choice.IsEnabled = available;
        if (available) { choice.Content = label; return; }
        var content = new StackPanel { Spacing = 2 };
        content.Children.Add(new TextBlock { Text = label });
        content.Children.Add(new TextBlock { Text = PolicyText.TurnedOff, TextWrapping = TextWrapping.Wrap });
        choice.Content = content;
        AutomationProperties.SetName(choice, $"{label}. {PolicyText.TurnedOff}");
    }

    // Local, validated brand assets render before any elevation request and
    // stay visible after a refusal. High contrast keeps the system palette.
    private void ApplyBrand(Branding brand, BrandTheme theme)
    {
        string palette = "system";
        if (highContrast) palette = "high-contrast";
        else if (theme.HasPalette)
        {
            ApplyPalette(theme);
            palette = "brand";
        }
        AutomationProperties.SetHelpText(ProductName, $"Palette: {palette}");
        string logo = Path.Combine(AppContext.BaseDirectory, "Branding", "logo.svg");
        if (File.Exists(logo))
        {
            AutomationProperties.SetName(BrandLogo, $"{brand.Name} logo");
            AutomationProperties.SetHelpText(BrandLogo, "Brand logo loading");
            BrandLogo.Visibility = Visibility.Visible;
            _ = LoadLogoAsync(logo);
        }
        else if (!string.IsNullOrWhiteSpace(brand.LogoEmoji))
        {
            BrandEmoji.Text = brand.LogoEmoji;
            AutomationProperties.SetName(BrandEmoji, brand.LogoEmoji);
            BrandEmoji.Visibility = Visibility.Visible;
        }
    }

    private async Task LoadLogoAsync(string path)
    {
        try
        {
            var source = new SvgImageSource { RasterizePixelHeight = 112 };
            using var stream = File.OpenRead(path);
            var status = await source.SetSourceAsync(stream.AsRandomAccessStream());
            if (status != SvgImageSourceLoadStatus.Success) throw new InvalidDataException($"SVG status {status}");
            BrandLogo.Source = source;
            AutomationProperties.SetHelpText(BrandLogo, "Brand logo loaded");
        }
        catch (Exception error)
        {
            // The product and distribution names remain; never fetch a fallback.
            BrandLogo.Visibility = Visibility.Collapsed;
            AutomationProperties.SetHelpText(BrandLogo, $"Brand logo failed: {error.GetType().Name}");
        }
    }

    private TextBlock[] BrandedText => new[] { ProductName, DistributionName, PolicyTurnedOff, PreviewStatus, StatusTitle, StatusBody, SystemStep, SystemTitle, SystemIntro, SystemProblem, AccountStep, AccountTitle, AccountIntro, LinuxReplaceWindowsDetail, InstallBlockedReason, ReviewStep, ReviewTitle, InstallGateStatus, ManageNote, InstallRecoveryText, ConnectionStatus, StartupRouteText, StartupObservations };

    // The lightweight-styling keys that feed AccentButtonStyle's states for
    // every accent button (Next, Install, Restart now) in the card.
    private static readonly string[] AccentFillKeys = { "AccentButtonBackground", "AccentButtonBackgroundPointerOver", "AccentButtonBackgroundPressed", "AccentButtonBorderBrush", "AccentButtonBorderBrushPointerOver", "AccentButtonBorderBrushPressed" };
    private static readonly string[] AccentLabelKeys = { "AccentButtonForeground", "AccentButtonForegroundPointerOver", "AccentButtonForegroundPressed" };

    // What ApplyPalette set, so ResetPalette undoes only that.
    private bool groundApplied;
    private bool accentApplied;

    // Undo ApplyPalette so the system palette shows again. Clearing the local
    // values lets the XAML styles' theme resources apply, and those follow
    // later theme and high contrast changes.
    private void ResetPalette()
    {
        if (groundApplied)
        {
            BrandRoot.ClearValue(Panel.BackgroundProperty);
            BrandRoot.RequestedTheme = ElementTheme.Default;
            BrandCard.ClearValue(Border.BackgroundProperty);
            foreach (var block in BrandedText) block.ClearValue(TextBlock.ForegroundProperty);
            groundApplied = false;
        }
        if (accentApplied)
        {
            foreach (string key in AccentFillKeys.Concat(AccentLabelKeys)) BrandRoot.Resources.Remove(key);
            accentApplied = false;
        }
    }

    private void ApplyPalette(BrandTheme theme)
    {
        static SolidColorBrush Brush(BrandColor color) => new(ColorHelper.FromArgb(255, color.R, color.G, color.B));
        if (theme.Background is { } background)
        {
            BrandRoot.RequestedTheme = theme.Ground == BrandGround.Dark ? ElementTheme.Dark : ElementTheme.Light;
            BrandRoot.Background = Brush(background);
            BrandCard.Background = Brush(theme.Card!.Value);
            var text = Brush(theme.Text!.Value);
            foreach (var block in BrandedText) block.Foreground = text;
            groundApplied = true;
        }
        if (theme.Accent is { } accent)
        {
            var fill = Brush(accent);
            var label = Brush(theme.AccentText!.Value);
            foreach (string key in AccentFillKeys) BrandRoot.Resources[key] = fill;
            foreach (string key in AccentLabelKeys) BrandRoot.Resources[key] = label;
            accentApplied = true;
        }
    }

    private async void Connect_Click(object sender, RoutedEventArgs args) => await ConnectAsync();

    // One elevation, the startup read, then for a new installation the list
    // of systems: the same calls, in the same order, as the clicks on Read
    // startup status and Read Linux configuration.
    private async Task ConnectAsync()
    {
        EnableAction(ConnectButton, false);
        ConnectionStatus.Text = "Requesting administrator permission";
        var requesting = controller.RequestPermissionAsync();
        RenderPage();
        await requesting;
        UpdateConnection();
        if (controller.Connection == ConnectionState.Ready && controller.Route == StartupRoute.Assessment && configuration is null && configurationRead is null)
            await ReadConfigurationAsync();
    }

    private async void StatusRetry_Click(object sender, RoutedEventArgs args)
    {
        var retry = MigrateFlow.Status(controller.Connection, controller.Problem, configurationError is not null).Retry;
        if (retry == MigrateRetry.Connect) await ConnectAsync();
        else if (retry == MigrateRetry.ReadConfiguration) await ReadConfigurationAsync();
    }

    private async void Disconnect_Click(object sender, RoutedEventArgs args)
    {
        EnableAction(DisconnectButton, false);
        Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(DisconnectButton, $"ConfigurationReadPending:{configurationRead is not null}");
        InvalidateConfigurationRead();
        EnableAction(ConfigurationButton, false);
        ConnectionStatus.Text = "Disconnecting engine";
        ClearConfiguration();
        // An open maintenance session holds no grant the user has confirmed;
        // it closes with the engine connection.
        if (maintenanceGate is { } maintenance) { maintenanceGate = null; await maintenance.DisposeAsync(); }
        // The engine stops a Linux window this session started when it closes.
        if (vmGate is { } vm) { vmGate = null; await vm.DisposeAsync(); }
        try { await controller.DisposeAsync(); }
        catch (Exception error) { ConnectionStatus.Text = $"Disconnect pending: {error.Message}"; }
        UpdateConnection();
    }

    private async void Configuration_Click(object sender, RoutedEventArgs args) => await ReadConfigurationAsync();

    private async Task ReadConfigurationAsync()
    {
        EnableAction(ConfigurationButton, false);
        using var read = new CancellationTokenSource();
        configurationRead = read;
        long generation = ++configurationGeneration;
        Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(ConfigurationButton, $"ConfigurationGeneration:{generation}; State:pending");
        long flushedRequest = 0;
        configurationError = null;
        RenderPage();
        try
        {
            var snapshot = await controller.ReadConfigurationAsync(read.Token, id =>
            {
                Interlocked.Exchange(ref flushedRequest, id);
                DispatcherQueue.TryEnqueue(() =>
                {
                    if (generation == configurationGeneration && ReferenceEquals(configurationRead, read))
                        Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(ConfigurationButton, $"ConfigurationGeneration:{generation}; Request:{id}; State:pending");
                });
            });
            if (generation != configurationGeneration || controller.Connection != ConnectionState.Ready) return;
            var observed = new ConsumerConfiguration(snapshot.BrandId);
            configurationBrandId = snapshot.BrandId;
            configurationSteps = snapshot.Steps.ToArray();
            observed.ApplyCatalogue(ConfigurationProjection.ToCatalogue(snapshot));
            observed.ApplyOrganizationPolicy(policy);
            updatingConfiguration = true;
            configuration = observed;
            requestedPage = MigratePage.System;
            // The engine's snapshot offers only the images policy allows; a
            // DefaultImage it offers starts selected.
            ShowImages(observed);
            StorageChoice.ItemsSource = snapshot.Storage;
            LinuxDiskSize.Value = observed.DiskSizeGb;
            // A size the organization fixed replaces the size control.
            LinuxDiskSize.Visibility = observed.FixedDiskSizeGb is null ? Visibility.Visible : Visibility.Collapsed;
            FixedDiskSizeText.Text = observed.FixedDiskSizeGb is int fixedGb ? PolicyText.FixedDiskSize(fixedGb) : "";
            FixedDiskSizeText.Visibility = observed.FixedDiskSizeGb is null ? Visibility.Collapsed : Visibility.Visible;
            LinuxEncryption.SelectedItem = LinuxEncryption.Items.OfType<Microsoft.UI.Xaml.Controls.ComboBoxItem>().Single(item => (string)item.Tag == observed.Encryption);
            LinuxWindowsLook.IsChecked = observed.WindowsLook;
            LinuxReplaceWindows.IsChecked = false;
            // The engine offers "Replace Windows" only where its policy allows
            // it (install_policy.go); it refuses the plan otherwise.
            var replaceOffered = snapshot.Policy.ReplaceWindowsOffered ? Visibility.Visible : Visibility.Collapsed;
            LinuxReplaceWindows.Visibility = replaceOffered;
            LinuxReplaceWindowsDetail.Visibility = replaceOffered;
            RenderApps(observed);
            ConfigurationObservation.Text = $"Catalogue: {snapshot.CatalogueSource}; channel: {snapshot.Policy.Channel}; storage: {snapshot.StorageStatus}; installation authorization: unavailable";
            ConfigurationObservation.Visibility = Visibility.Visible;
        }
        // The reason is shown, not swallowed: probe 44863395935 stopped on
        // this text with nothing to say which step of the read failed.
        catch (Exception error)
        {
            if (generation == configurationGeneration)
            {
                ClearConfiguration();
                configurationError = ConfigurationFailure(error);
                ConfigurationObservation.Text = configurationError;
                ConfigurationObservation.Visibility = Visibility.Visible;
            }
        }
        finally
        {
            if (ReferenceEquals(configurationRead, read)) configurationRead = null;
            if (generation == configurationGeneration) { updatingConfiguration = false; ConfigurationButton.IsEnabled = controller.Connection == ConnectionState.Ready; Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(ConfigurationButton, $"ConfigurationGeneration:{generation}; Request:{Interlocked.Read(ref flushedRequest)}; State:completed"); }
        }
        if (generation == configurationGeneration) RefreshConfiguration();
        RenderPage();
    }

    private void InvalidateConfigurationRead()
    {
        ++configurationGeneration;
        configurationRead?.Cancel();
    }

    private void ClearConfiguration()
    {
        configuration = null;
        ConfigurationObservation.Visibility = Visibility.Collapsed;
        ProfileAccountsPanel.Visibility = Visibility.Collapsed;
        ProfileAccountWarnings.Children.Clear();
        ProfileAccountEditors.Children.Clear();
        AppChoices.Children.Clear();
        AppsPanel.Visibility = Visibility.Collapsed;
        ImageChoice.SelectedItem = null; StorageChoice.SelectedItem = null;
        ImageChoice.Items.Clear(); StorageChoice.ItemsSource = null;
        LinuxUsername.Text = ""; LinuxHostname.Text = "";
        LinuxPassword.Password = ""; LinuxPasswordConfirmation.Password = ""; LinuxLuksPassphrase.Password = "";

        LinuxEncryption.SelectedItem = null; LinuxDiskSize.Value = double.NaN; LinuxWindowsLook.IsChecked = false; LinuxReplaceWindows.IsChecked = false;
        ImageFacts.Text = ""; StorageFacts.Text = ""; InstallBlockedReason.Text = "";
        _ = DiscardInstallGrantAsync();
    }

    private void ConfigurationChanged(object sender, object args)
    {
        // Optional hosted fixture change-sequence receipt only. No password value
        // is exposed and no configuration/operation capability is granted.
        if (observeFixtureInput && ReferenceEquals(sender,LinuxPassword))
        { passwordChanges=Math.Min(passwordChanges+1,1000000); Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(LinuxPassword,$"InputChangeSequence:{passwordChanges}"); }
        if (observeFixtureInput && ReferenceEquals(sender,LinuxPasswordConfirmation))
        { confirmationChanges=Math.Min(confirmationChanges+1,1000000); Microsoft.UI.Xaml.Automation.AutomationProperties.SetHelpText(LinuxPasswordConfirmation,$"InputChangeSequence:{confirmationChanges}"); }
        RefreshConfiguration();
    }

    private void RefreshConfiguration()
    {
        if (updatingConfiguration || configuration is null) return;
        configuration.SelectImage(ChosenImage?.Id ?? "");
        configuration.SelectStorage((StorageChoice.SelectedItem as NativeConfigurationStorage)?.Id ?? "");
        configuration.Username = LinuxUsername.Text;
        configuration.Password = LinuxPassword.Password;

        configuration.PasswordConfirmation = LinuxPasswordConfirmation.Password;
        configuration.Hostname = LinuxHostname.Text;
        configuration.DiskSizeGb = double.IsNaN(LinuxDiskSize.Value) ? 0 : (int)LinuxDiskSize.Value;
        configuration.Encryption = (LinuxEncryption.SelectedItem as Microsoft.UI.Xaml.Controls.ComboBoxItem)?.Tag as string ?? "";
        configuration.LuksPassphrase = LinuxLuksPassphrase.Password;
        configuration.WindowsLook = LinuxWindowsLook.IsChecked == true;
        configuration.ReplaceWindows = LinuxReplaceWindows.IsChecked == true;
        foreach (var box in AppChoices.Children.OfType<CheckBox>())
            configuration.SelectApp((string)box.Tag, box.IsChecked == true);
        ImageFacts.Text = configuration.SelectedImage is null ? "Choose an observed image" :
            $"{configuration.SelectedImage.ImageRef}; admission: {configuration.SelectedImage.Admitted}; content verified: {configuration.SelectedImage.ContentVerified}; MOK enrollment required: {configuration.SelectedImage.RequiresMokEnrollment}";
        StorageFacts.Text = configuration.SelectedStorage is null ? "Choose an assessed volume; no drive is selected automatically" :
            configuration.SelectedStorage.NewVolume ? $"The install makes a new drive for Linux from free space on drive {configuration.SelectedStorage.DriveLetter}:. Drive {configuration.SelectedStorage.DriveLetter}: stays encrypted. The Linux disk can be up to {configuration.SelectedStorage.MaximumRootDiskSizeGb} GB." :
            $"{configuration.SelectedStorage.DriveLetter}: {configuration.SelectedStorage.FreeBytes} available bytes; partition: {configuration.SelectedStorage.PartitionGuid}; NTFS: {configuration.SelectedStorage.NtfsSerial}";
        InstallBlockedReason.Text = configuration.InstallationBlockedReason;
        LinuxLuksPassphrase.Visibility = configuration.Encryption == "luks-passphrase" ? Visibility.Visible : Visibility.Collapsed;
        _ = ReadInstallSpaceAsync();
        RenderPage();
        RenderVM();
        // Any change to the plan on screen discards an earlier grant and its
        // install session; the new plan needs its own engine check.
        _ = DiscardInstallGrantAsync();
    }

    // The Apps section (SPEC §4.3): one checkbox per app the engine detected,
    // all checked to start. No detected app hides the section.
    private void RenderApps(ConsumerConfiguration model)
    {
        AppChoices.Children.Clear();
        int index = 0;
        foreach (var app in model.DetectedApps)
        {
            var box = new CheckBox { Content = ConsumerConfiguration.AppLabel(app), IsChecked = model.IsAppSelected(app.Flatpak), Tag = app.Flatpak };
            AutomationProperties.SetAutomationId(box, $"AppChoice{index++}");
            AutomationProperties.SetHelpText(box, app.Flatpak);
            box.Checked += ConfigurationChanged;
            box.Unchecked += ConfigurationChanged;
            AppChoices.Children.Add(box);
        }
        AppsPanel.Visibility = model.DetectedApps.Count == 0 ? Visibility.Collapsed : Visibility.Visible;
    }

    // The list of systems: stable systems first, each with its base and status.
    private void ShowImages(ConsumerConfiguration model)
    {
        ImageChoice.Items.Clear();
        int index = 0;
        foreach (var image in MigrateFlow.Ordered(model.Images))
        {
            var text = new StackPanel { Spacing = 4, Padding = new Thickness(0, 8, 0, 8) };
            text.Children.Add(new TextBlock { Text = MigrateFlow.ImageTitle(image), Style = TextStyle("BodyStrongTextBlockStyle") });
            // No Foreground inside a list item: it would break the selected
            // state in high contrast, where the line keeps full contrast.
            text.Children.Add(new TextBlock { Text = MigrateFlow.ImageDetail(image), Style = TextStyle("BodyTextBlockStyle"), Opacity = highContrast ? 1 : 0.8 });
            // The code name in small print (catalog/README.md "Display names").
            if (MigrateFlow.ImageCodeName(image) is { Length: > 0 } codeName)
                text.Children.Add(new TextBlock { Text = codeName, Style = TextStyle("CaptionTextBlockStyle"), Opacity = highContrast ? 1 : 0.7 });
            if (!image.Admitted) text.Children.Add(new TextBlock { Text = image.AdmissionBlockedReason, TextWrapping = TextWrapping.Wrap });
            var item = new ListViewItem { Content = text, Tag = image };
            AutomationProperties.SetAutomationId(item, $"ImageChoice{index++}");
            AutomationProperties.SetName(item, MigrateFlow.ImageName(image));
            ImageChoice.Items.Add(item);
        }
        SelectImageItem(model.SelectedImage);
    }

    private ConfigurationImage? ChosenImage => (ImageChoice.SelectedItem as ListViewItem)?.Tag as ConfigurationImage;

    private void SelectImageItem(ConfigurationImage? image) =>
        ImageChoice.SelectedItem = ImageChoice.Items.OfType<ListViewItem>().FirstOrDefault(item => image is not null && (item.Tag as ConfigurationImage)?.Id == image.Id);

    // What the selected image needs on the selected drive beside its Linux
    // disk, from the engine (GetNativeInstallSpace). Until it answers the form
    // says so and Install stays disabled; then the disk size is lowered to
    // fit, as the Wails launchpad does. No answer falls back to the smallest
    // image's reserve; the engine still refuses a plan that does not fit.
    private async Task ReadInstallSpaceAsync()
    {
        var model = configuration;
        if (model?.PendingInstallSpace is not (string imageRef, string drive) || installSpaceRequested == (imageRef, drive)) return;
        installSpaceRequested = (imageRef, drive);
        ConfigurationInstallSpace? space = null;
        try { space = await controller.ReadInstallSpaceAsync(imageRef, drive); }
        catch { /* Unavailable: the fallback below. */ }
        if (installSpaceRequested == (imageRef, drive)) installSpaceRequested = null;
        if (!ReferenceEquals(configuration, model))
        {
            // A newer configuration read replaced this form: ask for its own.
            if (configuration is not null) RefreshConfiguration();
            return;
        }
        try
        {
            if (space is null) model.InstallSpaceUnavailable(imageRef, drive);
            else model.ApplyInstallSpace(space);
        }
        catch (InvalidDataException) { model.InstallSpaceUnavailable(imageRef, drive); }
        updatingConfiguration = true;
        try { LinuxDiskSize.Value = model.DiskSizeGb; }
        finally { updatingConfiguration = false; }
        RefreshConfiguration();
    }

    private async Task DiscardInstallGrantAsync()
    {
        if (installGate is { State: not InstallGateState.Idle }) await installGate.InvalidateAsync();
        UpdateInstallGate();
    }

    private void UpdateInstallGate()
    {
        var state = installGate?.State ?? InstallGateState.Idle;
        bool busy = state is InstallGateState.Preparing or InstallGateState.Confirming or InstallGateState.Started;
        PrepareInstallButton.IsEnabled = !busy && configuration is { FormProblem.Length: 0 } && controller.Connection == ConnectionState.Ready;
        InstallButton.IsEnabled = installGate?.CanInstall == true;
        // A refused check, or a plan changed after the check, can be checked again here.
        RecheckButton.Visibility = state is InstallGateState.Idle or InstallGateState.Refused or InstallGateState.Failed or InstallGateState.Cancelled
            ? Visibility.Visible : Visibility.Collapsed;
        RecheckButton.IsEnabled = PrepareInstallButton.IsEnabled;
        RenderInstallGateStatus();
        // The plan check can take minutes. The window stays responsive and
        // shows that the check is still running, with its elapsed time.
        bool checking = state is InstallGateState.Preparing or InstallGateState.Confirming;
        InstallGateBusy.Visibility = checking ? Visibility.Visible : Visibility.Collapsed;
        if (state == InstallGateState.Preparing)
        {
            if (checkTimer is null)
            {
                checkTimer = DispatcherQueue.CreateTimer();
                checkTimer.Interval = TimeSpan.FromSeconds(1);
                checkTimer.Tick += (_, _) => { if (closing || installGate?.State != InstallGateState.Preparing) checkTimer?.Stop(); else RenderInstallGateStatus(); };
            }
            if (!checkTimer.IsRunning) checkTimer.Start();
        }
        else checkTimer?.Stop();
        RenderInstallProgress(state);
        RenderPage();
    }

    private void RenderInstallGateStatus() =>
        InstallGateStatus.Text = InstallGateText.Status(installGate?.State ?? InstallGateState.Idle, installGate?.Reason ?? "", installGate?.CheckElapsed);

    // The legacy progress and done screens, word for word, from this
    // session's own install:progress events.
    private void RenderInstallProgress(InstallGateState state)
    {
        var progress = installGate?.Progress;
        bool finished = progress is not null && state is InstallGateState.Finished or InstallGateState.Restarting;
        bool installing = progress is not null && !finished && state is InstallGateState.Confirming or InstallGateState.Started or InstallGateState.Cancelling or InstallGateState.Failed;
        // RenderPage shows the progress or done page from the same facts (MigrateFlow.Page).
        if (progress is null) return;
        var grant = installGate!.Grant;
        var image = configuration?.Images.FirstOrDefault(candidate => candidate.ImageRef == grant?.ImageRef);
        if (installing)
        {
            ProgressTitle.Text = InstallProgressText.Title(brand);
            ProgressSubtitle.Text = InstallProgressText.Subtitle(image);
            ProgressStep.Text = progress.StepLabel;
            ProgressMessage.Text = progress.Message;
            InstallProgressBar.Value = progress.Percent;
            ProgressNotes.Children.Clear();
            var notes = InstallProgressText.Notes(progress, grant?.StorageDrive ?? "", brand);
            for (int index = 0; index < notes.Count; index++)
            {
                var note = new TextBlock { Text = notes[index], TextWrapping = TextWrapping.Wrap };
                AutomationProperties.SetAutomationId(note, $"ProgressNote{index}");
                ProgressNotes.Children.Add(note);
            }
            ProgressSteps.Children.Clear();
            foreach (var step in progress.Steps)
            {
                var item = new TextBlock { Text = step.Label, Style = TextStyle(step.State switch
                {
                    InstallStepState.Pending => "SecondaryBodyTextBlockStyle",
                    InstallStepState.Active => "BodyStrongTextBlockStyle",
                    _ => "BodyTextBlockStyle",
                }) };
                AutomationProperties.SetHelpText(item, step.State.ToString());
                ProgressSteps.Children.Add(item);
            }
            CancelInstallButton.IsEnabled = state == InstallGateState.Started;
        }
        if (finished)
        {
            DoneTitle.Text = InstallProgressText.DoneTitle(brand);
            DoneBody.Text = InstallProgressText.DoneBody(image, brand);
            DoneWarnings.Children.Clear();
            for (int index = 0; index < progress.Warnings.Count; index++)
            {
                var warning = new InfoBar
                {
                    Title = "Hardware compatibility warning",
                    Message = progress.Warnings[index],
                    Severity = InfoBarSeverity.Warning, IsOpen = true, IsClosable = false,
                };
                AutomationProperties.SetAutomationId(warning, $"DoneWarning{index}");
                DoneWarnings.Children.Add(warning);
            }
            DoneSafety.Text = InstallProgressText.DoneSafety;
            string? mok = InstallProgressText.MokEnrollment(image);
            DoneMok.Text = mok ?? "";
            DoneMok.Visibility = mok is null ? Visibility.Collapsed : Visibility.Visible;
            DoneHardwareWarnings.Children.Clear();
            foreach (string warning in progress.HardwareWarnings)
                DoneHardwareWarnings.Children.Add(new InfoBar { Message = warning, Severity = InfoBarSeverity.Warning, IsOpen = true, IsClosable = false });
            DoneWayBack.Text = MigrateFlow.WayBack(brand);
            DoneSaveWork.Text = InstallProgressText.SaveWork;
            RebootNowButton.IsEnabled = state == InstallGateState.Finished;
        }
    }

    private async void CancelInstall_Click(object sender, RoutedEventArgs args)
    {
        if (installGate is null) return;
        CancelInstallButton.IsEnabled = false;
        await installGate.CancelAsync();
        UpdateInstallGate();
    }

    // Reboot Later leaves the prepared restart in place, as the legacy app does.
    private void RebootLater_Click(object sender, RoutedEventArgs args) => Close();

    private async void RebootNow_Click(object sender, RoutedEventArgs args) => await RebootNowAsync();

    private async Task RebootNowAsync()
    {
        if (installGate is null) return;
        RebootNowButton.IsEnabled = false;
        try { await installGate.RebootAsync(); }
        catch (Exception error) { InstallGateStatus.Text = error.Message; }
        UpdateInstallGate();
    }

    private async void PrepareInstall_Click(object sender, RoutedEventArgs args)
    {
        // Next on the account page: the review page shows the engine's check.
        requestedPage = MigratePage.Review;
        RenderPage();
        await PrepareInstallAsync();
    }

    private void SystemNext_Click(object sender, RoutedEventArgs args) { requestedPage = MigratePage.Account; RenderPage(); }
    private void SystemBack_Click(object sender, RoutedEventArgs args) { requestedPage = MigratePage.Manage; RenderPage(); }
    private void AccountBack_Click(object sender, RoutedEventArgs args) { requestedPage = MigratePage.System; RenderPage(); }
    private void ReviewBack_Click(object sender, RoutedEventArgs args) { requestedPage = MigratePage.Account; RenderPage(); }

    private async Task PrepareInstallAsync()
    {
        if (configuration is null || configuration.FormProblem.Length != 0 || configurationBrandId.Length == 0) return;
        var draftConfiguration = configuration;
        var draft = configuration.CreateDraft();
        if (installGate is null)
        {
            installGate = new InstallGate(connector, configurationBrandId);
            installGate.Changed += () => DispatcherQueue.TryEnqueue(() => { if (!closing) UpdateInstallGate(); });
        }
        var preparing = installGate.PrepareAsync(draft);
        UpdateInstallGate();
        // Whatever the check's outcome, the form shows it: a check that
        // threw must not leave the buttons as they were while it ran.
        try { await preparing; }
        finally
        {
            if (ReferenceEquals(configuration, draftConfiguration) && installGate.Grant is { } grant)
            {
                configuration.ApplyProfileAccounts(grant);
                RenderProfileAccounts();
            }
            UpdateInstallGate();
        }
    }

    private void RenderProfileAccounts()
    {
        ProfileAccountWarnings.Children.Clear();
        ProfileAccountEditors.Children.Clear();
        if (configuration is null) { ProfileAccountsPanel.Visibility = Visibility.Collapsed; return; }
        ProfileAccountsPanel.Visibility = configuration.ProfileAccounts.Count == 0 ? Visibility.Collapsed : Visibility.Visible;
        foreach (string warning in configuration.ProfileWarnings)
        {
            var text = new TextBlock { Text = warning, TextWrapping = TextWrapping.Wrap };
            AutomationProperties.SetLiveSetting(text, AutomationLiveSetting.Polite);
            ProfileAccountWarnings.Children.Add(text);
        }
        int index = 0;
        foreach (var account in configuration.ProfileAccounts)
        {
            var editor = new TextBox { Header = $"Windows profile: {account.WindowsDir}", Text = account.LinuxUser, MaxLength = 32 };
            AutomationProperties.SetAutomationId(editor, $"ProfileAccount{index++}");
            AutomationProperties.SetName(editor, $"Linux username for Windows profile {account.WindowsDir}");
            string windowsDir = account.WindowsDir;
            editor.TextChanged += (_, _) =>
            {
                configuration?.EditProfileAccount(windowsDir, editor.Text);
                RefreshConfiguration();
            };
            ProfileAccountEditors.Children.Add(editor);
        }
    }

    // The confirmation repeats the legacy launchpad's own disclosures. Cancel
    // is the default button, so Enter never starts an install.
    private async void Install_Click(object sender, RoutedEventArgs args) => await ConfirmInstallAsync();

    private async Task ConfirmInstallAsync()
    {
        var gate = installGate;
        var grant = gate?.Grant;
        if (gate is null || !gate.CanInstall || grant is null) return;
        var disclosure = InstallDisclosure.For(brand, grant);
        var lines = new StackPanel { Spacing = 8 };
        for (int index = 0; index < disclosure.Lines.Count; index++)
        {
            var line = new TextBlock { Text = disclosure.Lines[index], TextWrapping = TextWrapping.Wrap };
            AutomationProperties.SetAutomationId(line, $"InstallDisclosure{index}");
            lines.Children.Add(line);
        }
        var dialog = new ContentDialog
        {
            Title = "Ready to install", Content = lines, PrimaryButtonText = disclosure.Action, CloseButtonText = disclosure.Cancel,
            DefaultButton = ContentDialogButton.Close, XamlRoot = Content.XamlRoot, Style = DialogStyle,
        };
        AutomationProperties.SetAutomationId(dialog, "InstallConfirmation");
        InstallButton.IsEnabled = false;
        var answer = await dialog.ShowAsync();
        if (answer == ContentDialogResult.Primary)
        {
            var confirming = gate.ConfirmAsync(configurationSteps);
            UpdateInstallGate();
            await confirming;
        }
        UpdateInstallGate();
    }

    // The legacy Linux window screens, word for word, from this session's
    // VM status and vm:progress events.
    private void RenderVM()
    {
        VMPanel.Visibility = VMShown ? Visibility.Visible : Visibility.Collapsed;
        if (VMPanel.Visibility != Visibility.Visible) return;
        var image = ChosenImage;
        string blocked = VMText.PrepareBlockedReason(image?.ImageRef, LinuxUsername.Text, LinuxPassword.Password, LinuxPasswordConfirmation.Password);
        var view = VMScreen.For(vmGate, brand, image?.Name, blocked);
        VMLines.Children.Clear();
        foreach (var line in view.Lines)
        {
            var block = new TextBlock { Text = line.Text, TextWrapping = TextWrapping.Wrap };
            if (line.Id == "VMTitle") { block.Style = TextStyle("SubtitleTextBlockStyle"); AutomationProperties.SetHeadingLevel(block, AutomationHeadingLevel.Level2); }
            AutomationProperties.SetAutomationId(block, line.Id);
            VMLines.Children.Add(block);
        }
        VMProgressBar.Visibility = view.ShowProgress ? Visibility.Visible : Visibility.Collapsed;
        VMProgressBar.Value = view.ProgressValue;
        VMButtons.Children.Clear();
        foreach (var action in view.Buttons)
        {
            var button = new Button { Content = action.Label, IsEnabled = action.Enabled };
            AutomationProperties.SetAutomationId(button, action.Id);
            string id = action.Id;
            button.Click += (_, _) => VM_Click(id);
            VMButtons.Children.Add(button);
        }
    }

    private async void VM_Click(string id)
    {
        if (id == "ReadVMStatus")
        {
            string? brandId = connector.AuthenticatedBrandId;
            if (brandId is null) return;
            if (vmGate is null)
            {
                vmGate = new VMGate(connector, brandId);
                var gate = vmGate;
                gate.Changed += () => DispatcherQueue.TryEnqueue(async () =>
                {
                    if (closing) return;
                    // The legacy screen read the VM again after these events.
                    if (gate.Progress?.Stage is "started" or "stopped" or "needs_recovery" or "runtime-ready" && gate.State == VMGateState.Open) await gate.RefreshAsync();
                    RenderVM();
                });
            }
            var opening = vmGate.OpenAsync();
            RenderVM();
            await opening;
            RenderVM();
            return;
        }
        var vm = vmGate;
        if (vm is null) return;
        var image = ChosenImage;
        var plan = id switch
        {
            "StartInWindow" => new NativeVMPlan { Action = VMActions.Prepare, ImageRef = image?.ImageRef, Username = LinuxUsername.Text, Password = LinuxPassword.Password },
            "SetUpRuntime" => new NativeVMPlan { Action = VMActions.InstallRuntime },
            "ShutDownLinux" => new NativeVMPlan { Action = VMActions.Stop },
            "ForceStopLinux" or "CancelSetup" => new NativeVMPlan { Action = VMActions.ForceStop },
            "StartLinuxAgain" or "BootInVM" => new NativeVMPlan { Action = VMActions.Boot },
            _ => throw new InvalidDataException("Unsupported VM action"),
        };
        if (plan.Action == VMActions.Prepare && VMText.PrepareBlockedReason(plan.ImageRef, plan.Username ?? "", plan.Password ?? "", LinuxPasswordConfirmation.Password).Length != 0) return;
        // Force stop asks the legacy question; every other action ran on the click.
        bool ask = id == "ForceStopLinux";
        var running = vm.RunAsync(plan, async _ =>
        {
            if (!ask) return true;
            var dialog = new ContentDialog
            {
                Content = new TextBlock { Text = VMText.ForceStopConfirm, TextWrapping = TextWrapping.Wrap },
                PrimaryButtonText = ActionVerb(VMText.ForceStop), CloseButtonText = "Cancel", DefaultButton = ContentDialogButton.Close, XamlRoot = Content.XamlRoot, Style = DialogStyle,
            };
            AutomationProperties.SetAutomationId(dialog, "VMForceStopConfirmation");
            return await dialog.ShowAsync() == ContentDialogResult.Primary;
        });
        RenderVM();
        bool ran = await running;
        // As the legacy screen did, the password leaves the form once preparation starts.
        if (ran && plan.Action == VMActions.Prepare) { LinuxPassword.Password = ""; LinuxPasswordConfirmation.Password = ""; }
        RenderVM();
    }

    private string StepLabel(string id) => configurationSteps.FirstOrDefault(step => step.Id == id)?.Label ?? id;

    // The legacy Manage and Recovery screens, word for word. Every action
    // runs through its own install-purpose session: the engine reads the
    // installation, grants one action, and runs it on one confirmation.
    private void RenderMaintenance()
    {
        var view = controller.Connection == ConnectionState.Ready ? MaintenanceScreen.For(controller.Route, controller.Snapshot, maintenanceGate, brand, StepLabel) : null;
        MaintenancePanel.Visibility = view is null ? Visibility.Collapsed : Visibility.Visible;
        if (view is null) return;
        MaintenanceLines.Children.Clear();
        foreach (var line in view.Lines)
        {
            if (line.ReadOnlyValue)
            {
                var value = new TextBox { Text = line.Text, IsReadOnly = true, TextWrapping = TextWrapping.Wrap };
                AutomationProperties.SetAutomationId(value, line.Id);
                AutomationProperties.SetName(value, line.Id switch
                {
                    "InstalledBootSource" => "Installed Linux source image",
                    "InstalledBootKernel" => "Installed Linux kernel",
                    "InstalledBootId" => "Verified Linux boot ID",
                    _ => "Windows folder bridge",
                });
                MaintenanceLines.Children.Add(value);
                continue;
            }
            var block = new TextBlock { Text = line.Text, TextWrapping = TextWrapping.Wrap };
            if (line.Id is "ManageTitle" or "RecoveryTitle") { block.Style = TextStyle("SubtitleTextBlockStyle"); AutomationProperties.SetHeadingLevel(block, AutomationHeadingLevel.Level2); }
            else if (line.Id is "ManageCardTitle" or "ManageInstalledTitle" or "RecoverySafe" or "RecoveryBootState") block.Style = TextStyle("BodyStrongTextBlockStyle");
            AutomationProperties.SetAutomationId(block, line.Id);
            MaintenanceLines.Children.Add(block);
        }
        var info = maintenanceGate?.Info;
        DeleteLinuxData.Visibility = view.OfferDeleteData ? Visibility.Visible : Visibility.Collapsed;
        DeleteLinuxData.Content = $"{MaintenanceText.DeleteData}\n{MaintenanceText.DeleteDataDetail}";
        if (!view.OfferDeleteData) DeleteLinuxData.IsChecked = false;
        GiveSpaceBack.Visibility = view.OfferPartition && info is not null ? Visibility.Visible : Visibility.Collapsed;
        GiveSpaceBack.Content = info is null ? "" : $"{MaintenanceText.GiveBack(info)}\n{MaintenanceText.GiveBackDetail(info)}";
        if (!view.OfferPartition) GiveSpaceBack.IsChecked = false;
        MaintenanceStatus.Text = view.Status;
        MaintenanceButtons.Children.Clear();
        foreach (var action in view.Buttons)
        {
            var button = new Button { Content = action.Label, IsEnabled = action.Enabled };
            AutomationProperties.SetAutomationId(button, action.Id);
            string id = action.Id, label = action.Label;
            button.Click += (_, _) => Maintenance_Click(id, label);
            MaintenanceButtons.Children.Add(button);
        }
    }

    private async void Maintenance_Click(string id, string label)
    {
        bool recovery = controller.Route == StartupRoute.Recovery;
        switch (id)
        {
            case "CloseWindow": Close(); return;
            case "Reinstall": requestedPage = MigratePage.System; Configuration_Click(ConfigurationButton, new RoutedEventArgs()); return;
            case "ReadInstallation":
                string? brandId = connector.AuthenticatedBrandId;
                if (brandId is null) return;
                maintenanceGate ??= new MaintenanceGate(connector, brandId);
                var opening = maintenanceGate.OpenAsync();
                RenderMaintenance();
                await opening;
                RenderMaintenance();
                return;
        }
        var gate = maintenanceGate;
        if (gate is null || gate.State != MaintenanceGateState.Observed) return;
        var plan = new NativeMaintenancePlan
        {
            Action = id switch
            {
                "UninstallLinux" or "RemoveLinux" => MaintenanceActions.Uninstall,
                "KeepWindowsOnly" => MaintenanceActions.RestoreWindowsBoot,
                "RepairBoot" => MaintenanceActions.RepairBoot,
                "TryAgain" => MaintenanceActions.TryAgain,
                "RestartIntoLinux" => MaintenanceActions.BootLinux,
                _ => throw new InvalidDataException("Unsupported maintenance action"),
            },
            // The Recovery screen's Remove keeps the Linux data, as the legacy one did.
            DeleteRootDisk = id == "UninstallLinux" && DeleteLinuxData.IsChecked == true,
            RemovePartition = id == "UninstallLinux" && GiveSpaceBack.IsChecked == true && GiveSpaceBack.Visibility == Visibility.Visible,
        };
        var preparing = gate.PrepareAsync(plan);
        RenderMaintenance();
        await preparing;
        RenderMaintenance();
        if (!gate.CanConfirm || gate.Grant is not { } grant) return;
        string? question = MaintenanceText.Confirmation(grant, recovery, brand);
        if (question is not null)
        {
            // The primary button names the action, as the button that opened it does.
            var dialog = new ContentDialog
            {
                Content = new TextBlock { Text = question, TextWrapping = TextWrapping.Wrap },
                PrimaryButtonText = ActionVerb(label), CloseButtonText = "Cancel", DefaultButton = ContentDialogButton.Close, XamlRoot = Content.XamlRoot, Style = DialogStyle,
            };
            AutomationProperties.SetAutomationId(dialog, "MaintenanceConfirmation");
            if (await dialog.ShowAsync() != ContentDialogResult.Primary)
            {
                await gate.DeclineAsync();
                RenderMaintenance();
                return;
            }
        }
        var confirming = gate.ConfirmAsync();
        RenderMaintenance();
        await confirming;
        RenderMaintenance();
    }

    private void UpdateConnection()
    {
        ConnectionStatus.Text = controller.Problem is null ? controller.Connection.ToString()
            : $"{controller.Connection}: {controller.Problem}";
        EnableAction(ConnectButton, controller.CanRequestPermission);
        EnableAction(ConfigurationButton, controller.Connection == ConnectionState.Ready);
        if (controller.Connection != ConnectionState.Ready) ClearConfiguration();
        ConnectButton.Content = controller.Connection == ConnectionState.PermissionDeclined ? "Retry administrator permission" : "Read startup status";
        EnableAction(DisconnectButton, controller.Connection is ConnectionState.Ready or ConnectionState.DisconnectPending);
        DisconnectButton.Content = controller.Connection == ConnectionState.DisconnectPending ? "Retry disconnect" : "Disconnect engine";
        StartupRouteText.Text = controller.Connection == ConnectionState.Ready ? controller.Route switch
        {
            StartupRoute.Assessment => "Review your computer before installation",
            StartupRoute.Progress => "An installation is running",
            StartupRoute.Manage => "Manage the existing installation",
            StartupRoute.Recovery => "Review the previous installation attempt",
            StartupRoute.Interrupted => "Finish or remove the interrupted installation",
            _ => throw new InvalidDataException("Unsupported startup route")
        } : "Startup status has not been read";
        var observed = controller.Snapshot;
        StartupObservations.Text = observed is null ? "No authenticated startup observations" :
            $"Running: {observed.Status.Running}; Existing: {observed.Status.Existing}; Lifecycle: {observed.LastRun?.State ?? ""}; Recovery: {observed.Recovery?.Verdict ?? ""}; Install: {observed.InstallRecovery?.Class ?? ""}";
        // The engine's own text for the interrupted attempt. No action runs
        // from this preview; the safe actions need the install route.
        var interrupted = controller.Connection == ConnectionState.Ready && controller.Route == StartupRoute.Interrupted ? observed?.InstallRecovery : null;
        InstallRecoveryText.Text = interrupted is null ? "" : $"{interrupted.Title} {interrupted.Message}";
        InstallRecoveryText.Visibility = interrupted is null ? Visibility.Collapsed : Visibility.Visible;
        RenderMaintenance();
        RenderPage();
        RenderVM();
    }

    // A style of the Windows type ramp, or of this window, for text made in code.
    private Style TextStyle(string key) =>
        (Style)(RootScroll.Resources.TryGetValue(key, out object? local) ? local : Application.Current.Resources[key]);

    // A ContentDialog made in code needs the WinUI default style, or it
    // shows the older dialog template.
    private static Style DialogStyle => (Style)Application.Current.Resources["DefaultContentDialogStyle"];

    // A dialog button repeats the label of the button that opened it,
    // without the ellipsis that says a dialog follows.
    private static string ActionVerb(string label) => label.TrimEnd('…', '.', ' ');

    // Kept in a field: a WinRT UISettings only raises ColorValuesChanged
    // while the object that subscribed is still alive.
    private readonly Windows.UI.ViewManagement.UISettings uiSettings = new();
    private readonly Windows.UI.ViewManagement.AccessibilitySettings accessibility = new();

    private bool highContrast => accessibility.HighContrast;

    private static void Show(UIElement element, bool shown) => element.Visibility = shown ? Visibility.Visible : Visibility.Collapsed;

    // Linux in a window belongs to a chosen plan or to an installation.
    private bool VMShown => controller.Connection == ConnectionState.Ready && shownPage is MigratePage.Review or MigratePage.Manage;

    // One page of the move at a time (MigrateFlow.Page). The mode chooser
    // shows only while no step of a move is open.
    private void RenderPage()
    {
        var page = MigrateFlow.Page(new(controller.Connection, controller.Route, configuration is not null,
            installGate?.State ?? InstallGateState.Idle, installGate?.Progress is not null, requestedPage));
        Show(StatusPage, page == MigratePage.Status);
        Show(SystemPage, page == MigratePage.System);
        Show(AccountPage, page == MigratePage.Account);
        Show(ReviewPage, page == MigratePage.Review);
        Show(ManagePage, page == MigratePage.Manage);
        Show(ProgressPanel, page == MigratePage.Progress);
        Show(DonePanel, page == MigratePage.Done);
        Show(PreviewStatus, page is MigratePage.Status or MigratePage.System);
        bool midMove = MigrateShown && page is MigratePage.Account or MigratePage.Review or MigratePage.Progress or MigratePage.Done;
        Show(ModeChoice, modes.Initial != ShellMode.TurnedOff && !midMove);
        RenderStatus();
        SystemProblem.Text = configuration is null ? "" : MigrateFlow.SystemProblem(configuration);
        SystemNextButton.IsEnabled = configuration is not null && SystemProblem.Text.Length == 0;
        Show(SystemBackButton, controller.Route != StartupRoute.Assessment);
        ManageNote.Text = MigrateFlow.ManageNote(controller.Route);
        Show(ManageNote, ManageNote.Text.Length != 0);
        if (page == MigratePage.Review && configuration is not null)
        {
            ReviewSummary.Children.Clear();
            var lines = MigrateFlow.Review(configuration);
            for (int index = 0; index < lines.Count; index++)
            {
                var line = new TextBlock { Text = lines[index], TextWrapping = TextWrapping.Wrap };
                AutomationProperties.SetAutomationId(line, $"ReviewLine{index}");
                ReviewSummary.Children.Add(line);
            }
        }
        if (shownPage == page) return;
        bool vmWasShown = VMPanel.Visibility == Visibility.Visible;
        shownPage = page;
        if (VMShown != vmWasShown) RenderVM();
        // A new page starts at its top, with keyboard focus on its first or
        // safe control, unless the person works in the Details area: moving
        // focus or scrolling there would leave the focused action out of view.
        if (!loaded || !MigrateShown || FocusInDetails()) return;
        RootScroll.ChangeView(null, 0, null, true);
        Control? focus = page switch
        {
            MigratePage.System => ImageChoice,
            MigratePage.Account => LinuxUsername,
            MigratePage.Review => ReviewBackButton,
            MigratePage.Progress => CancelInstallButton,
            MigratePage.Done => RebootLaterButton,
            _ => null,
        };
        focus?.Focus(FocusState.Programmatic);
    }

    // An engine action in the Details area that becomes disabled while it
    // has focus first hands focus to the next enabled action, or to the
    // Details header. Otherwise WinUI moves focus on its own, to a control
    // that can be at the top of the page, and the area scrolls out of view.
    private void EnableAction(Button action, bool enabled)
    {
        if (!enabled && action.IsEnabled && action.FocusState != FocusState.Unfocused)
        {
            Control? next = new[] { DisconnectButton, ConfigurationButton, ConnectButton }.FirstOrDefault(other => other != action && other.IsEnabled);
            (next ?? DetailsExpander).Focus(FocusState.Programmatic);
        }
        action.IsEnabled = enabled;
    }

    private bool FocusInDetails()
    {
        if (Content?.XamlRoot is not { } root) return false;
        for (var element = Microsoft.UI.Xaml.Input.FocusManager.GetFocusedElement(root) as DependencyObject; element is not null; element = VisualTreeHelper.GetParent(element))
            if (ReferenceEquals(element, DetailsExpander)) return true;
        return false;
    }

    private void RenderStatus()
    {
        var status = MigrateFlow.Status(controller.Connection, controller.Problem, configurationError is not null);
        StatusTitle.Text = status.Title;
        StatusBody.Text = status.Body;
        Show(StatusBusy, status.Busy);
        Show(StatusRetryButton, status.Retry != MigrateRetry.None);
        StatusRetryButton.Content = status.RetryLabel;
        StatusRetryButton.IsEnabled = status.Retry == MigrateRetry.Connect ? controller.CanRequestPermission : configurationRead is null;
    }

    // ── E2E drive mode ───────────────────────────────────────────────────────
    // The drive performs the clicks a person makes, in the same order: the
    // automatic startup read (one elevation, then the Linux configuration),
    // then E2EDriveLoop fills the form, checks the plan and installs.
    private void StartDrive()
    {
        drive = new E2EDriveLoop(controller, this);
        driveTimer = DispatcherQueue.CreateTimer();
        driveTimer.Interval = TimeSpan.FromMilliseconds(E2EDriveLoop.PollMilliseconds);
        driveTimer.Tick += async (_, _) => await DriveTickAsync();
        driveTimer.Start();
    }

    private async Task DriveTickAsync()
    {
        if (driveTicking || closing || drive is null) return;
        driveTicking = true;
        try
        {
            // One permission request per window: a refused elevation is not
            // retried. The automatic startup read is the drive's read too.
            if (!driveConnectRequested)
            {
                driveConnectRequested = true;
                await EnsureStartupReadAsync();
                return;
            }
            if (controller.Connection != ConnectionState.Ready) return;
            await drive.TickAsync();
        }
        catch
        {
            // Drive mode is diagnostic and must never break the window.
        }
        finally { driveTicking = false; }
    }

    DriveObservation IE2EDriveView.Observe()
    {
        var state = installGate?.State ?? InstallGateState.Idle;
        var progress = installGate?.Progress;
        string? error = state is InstallGateState.Refused or InstallGateState.Failed ? installGate!.Reason : progress?.Error;
        // A failed configuration read leaves the form unread: the drive
        // report says why instead of an endless loading screen.
        if (error is null && configuration is null) error = configurationError;
        DriveScreen screen;
        if (controller.Connection != ConnectionState.Ready) screen = DriveScreen.Loading;
        else if (DonePanel.Visibility == Visibility.Visible) screen = DriveScreen.Done;
        else if (ProgressPanel.Visibility == Visibility.Visible) screen = DriveScreen.Progress;
        else screen = controller.Route switch
        {
            StartupRoute.Manage => DriveScreen.Control,
            StartupRoute.Recovery or StartupRoute.Interrupted => DriveScreen.Recovery,
            StartupRoute.Progress => DriveScreen.Progress,
            _ => configuration is null ? DriveScreen.Loading : DriveScreen.Launchpad,
        };
        // The Install action is two controls here: check the plan, then Install.
        bool? disabled = screen == DriveScreen.Launchpad ? !(PrepareInstallButton.IsEnabled || InstallButton.IsEnabled) : null;
        // While the engine checks or confirms the clicked plan, the hint is
        // what the window says about that check, elapsed time included.
        bool checking = state is InstallGateState.Preparing or InstallGateState.Confirming;
        string hint = checking ? InstallGateStatus.Text
            : disabled == true ? (string.IsNullOrEmpty(error) ? InstallBlockedReason.Text : error) : "";
        return new(screen, disabled, hint, progress?.Step ?? "", screen == DriveScreen.Done ? null : error,
            configuration?.SelectedImage?.ImageRef ?? "", configuration?.ObservedStorage);
    }

    // The window's text for a failed configuration read: the exception type
    // and message, bounded, without the quotes the drive report escapes.
    private static string ConfigurationFailure(Exception error)
    {
        string detail = $"{error.GetType().Name}: {error.Message}".Replace("\"", "").Replace("'", "");
        if (detail.Length > 300) detail = detail[..300];
        return $"Linux configuration observation is unavailable ({detail})";
    }

    DriveMappingObservation IE2EDriveView.MapInstall(E2EDriveDirective directive)
    {
        var model = configuration ?? throw new InvalidOperationException("The Linux configuration has not been read");
        var mapping = directive.ToInstallMapping();
        var outcome = model.ApplyDriveMapping(mapping, directive.RunId);
        if (!outcome.Mapped)
        {
            InstallBlockedReason.Text = outcome.BlockedReason;
            return outcome;
        }
        // Put the mapped plan on the form a person sees, then read it back
        // from those controls, as a person's edits are.
        updatingConfiguration = true;
        try
        {
            SelectImageItem(model.SelectedImage);
            var volumes = StorageChoice.ItemsSource as IEnumerable<NativeConfigurationStorage> ?? throw new InvalidOperationException("No observed storage is on the form");
            StorageChoice.SelectedItem = volumes.Single(volume => volume.Id == model.SelectedStorage!.Id);
            LinuxUsername.Text = model.Username;
            LinuxHostname.Text = model.Hostname;
            LinuxPassword.Password = mapping.Password;
            LinuxPasswordConfirmation.Password = mapping.Password;
            LinuxLuksPassphrase.Password = mapping.LuksPassphrase;
            LinuxDiskSize.Value = model.DiskSizeGb;
            LinuxEncryption.SelectedItem = LinuxEncryption.Items.OfType<ComboBoxItem>().Single(item => (string)item.Tag == model.Encryption);
            LinuxWindowsLook.IsChecked = model.WindowsLook;
            LinuxReplaceWindows.IsChecked = model.ReplaceWindows;
            foreach (var box in AppChoices.Children.OfType<CheckBox>())
                box.IsChecked = model.IsAppSelected((string)box.Tag);
        }
        finally { updatingConfiguration = false; }
        RefreshConfiguration();
        return outcome;
    }

    // Proof mode waits at the same real dialog as a person. The independent
    // UI Automation observer captures it before invoking its primary button.
    async Task<bool> IE2EDriveView.ClickInstallAsync()
    {
        requestedPage = MigratePage.Review;
        RenderPage();
        await PrepareInstallAsync();
        var gate = installGate;
        if (gate is null || !gate.CanInstall) return false;
        if (Environment.GetEnvironmentVariable("WOOTC_E2E_NATIVE_PROOF") == "1")
        {
            await ConfirmInstallAsync();
            return gate.State is InstallGateState.Confirming or InstallGateState.Started or InstallGateState.Finished;
        }
        InstallButton.IsEnabled = false;
        var confirming = gate.ConfirmAsync(configurationSteps);
        UpdateInstallGate();
        await confirming;
        UpdateInstallGate();
        return gate.State is InstallGateState.Confirming or InstallGateState.Started or InstallGateState.Finished;
    }

    Task IE2EDriveView.RebootAsync() => RebootNowAsync();
}

package main

import (
	"context"
	"errors"
	"testing"
)

func bitLockerC(status, protection string, percentage int) nativeStorageRow {
	return nativeStorageRow{DriveLetter: "C", DiskGUID: "11111111-1111-1111-1111-111111111111",
		PartitionGUID: "22222222-2222-2222-2222-222222222222", VolumeStatus: status,
		ProtectionStatus: protection, EncryptionPercentage: percentage}
}

func TestNewVolumeOfferOnlyFromFullyEncryptedC(t *testing.T) {
	free := uint64(120) << 30
	want := 120 - newVolumeKeepForWindowsGiB - minimumInstallReserveGiB - newVolumeHeadroomGiB
	for _, protection := range []string{"On", "Off"} {
		offer, ok := newVolumeOffer(bitLockerC("FullyEncrypted", protection, 100), "0123456789abcdef", free)
		if !ok || !offer.NewVolume || offer.DriveLetter != "C" || offer.MaximumRootDiskSizeGB != want || offer.FreeBytes != int64(free) || len(offer.ID) != 64 {
			t.Fatalf("protection %s: offer = %+v, %v", protection, offer, ok)
		}
	}
	refused := []struct {
		name   string
		row    nativeStorageRow
		serial string
		free   uint64
	}{
		{"encrypting", bitLockerC("EncryptionInProgress", "On", 60), "0123456789abcdef", free},
		{"decrypting", bitLockerC("DecryptionInProgress", "Off", 60), "0123456789abcdef", free},
		{"suspended", bitLockerC("EncryptionSuspended", "Off", 60), "0123456789abcdef", free},
		{"locked", bitLockerC("FullyEncrypted", "Unknown", 100), "0123456789abcdef", free},
		{"unencrypted", bitLockerC("FullyDecrypted", "Off", 0), "0123456789abcdef", free},
		{"not C", func() nativeStorageRow { r := bitLockerC("FullyEncrypted", "On", 100); r.DriveLetter = "D"; return r }(), "0123456789abcdef", free},
		{"no serial", bitLockerC("FullyEncrypted", "On", 100), "", free},
		{"too little room", bitLockerC("FullyEncrypted", "On", 100), "0123456789abcdef", uint64(65) << 30},
	}
	for _, c := range refused {
		if offer, ok := newVolumeOffer(c.row, c.serial, c.free); ok {
			t.Errorf("%s: unexpected offer %+v", c.name, offer)
		}
	}
	big, ok := newVolumeOffer(bitLockerC("FullyEncrypted", "On", 100), "0123456789abcdef", uint64(8192)<<30)
	if !ok || big.MaximumRootDiskSizeGB != newVolumeMaximumGiB {
		t.Fatalf("large C: offer = %+v", big)
	}
	other, _ := newVolumeOffer(bitLockerC("FullyEncrypted", "On", 100), "fedcba9876543210", free)
	if other.ID == big.ID {
		t.Fatal("the offer must bind to the NTFS identity of C:")
	}
}

func TestNewVolumeOfferOnlyWithoutAnotherVolume(t *testing.T) {
	if !offerNewVolume(nil) || offerNewVolume([]NativeConfigurationStorage{{DriveLetter: "F"}}) {
		t.Fatal("the offer exists only when no observed volume can hold Linux")
	}
}

func TestNewVolumeOfferFollowsPolicy(t *testing.T) {
	storage := []NativeConfigurationStorage{{DriveLetter: "C", NewVolume: true}, {DriveLetter: "F"}}
	cases := []struct {
		name string
		pol  SupportPolicy
		want int
	}{
		{"alpha", supportPolicyFor("alpha", Branding{}, false), 1},
		{"alpha in drive mode", supportPolicyFor("alpha", Branding{}, true), 1},
		{"beta", supportPolicyFor("beta", Branding{}, false), 1},
		{"beta in drive mode", supportPolicyFor("beta", Branding{}, true), 2},
		{"stable", supportPolicyFor("stable", Branding{}, false), 1},
	}
	for _, c := range cases {
		got := filterNewVolumeOffers(storage, c.pol)
		if len(got) != c.want || got[len(got)-1].DriveLetter != "F" {
			t.Errorf("%s: kept %+v", c.name, got)
		}
	}
}

func TestNewVolumeSizeAndRoom(t *testing.T) {
	if got := newVolumeSizeGiB(30, 25); got != 30+25+newVolumeHeadroomGiB {
		t.Fatalf("size = %d", got)
	}
	if got := newVolumeSizeGiB(30, 0); got != 30+minimumInstallReserveGiB+newVolumeHeadroomGiB {
		t.Fatalf("size with an unknown reserve = %d", got)
	}
	if err := newVolumeRoomRefusal(56, 0, false); err == nil {
		t.Fatal("unknown free space must refuse")
	}
	if err := newVolumeRoomRefusal(56, uint64(75)<<30, true); err == nil {
		t.Fatal("C: must keep room for Windows")
	}
	if err := newVolumeRoomRefusal(56, uint64(76)<<30, true); err != nil {
		t.Fatalf("room refused: %v", err)
	}
	if err := newVolumeRoomRefusal(0, uint64(500)<<30, true); err == nil {
		t.Fatal("an empty size must refuse")
	}
}

func TestNewVolumeBindingIsEngineOwned(t *testing.T) {
	offer, _ := newVolumeOffer(bitLockerC("FullyEncrypted", "On", 100), "0123456789abcdef", uint64(120)<<30)
	snapshot := NativeConfigurationSnapshot{StorageStatus: "observed", Storage: []NativeConfigurationStorage{offer},
		Images: []NativeConfigurationImage{{Image: Image{ImageRef: "ghcr.io/tuna-os/yellowfin:gnome"}, Admitted: true}}}
	plan := InstallConfig{ImageRef: "ghcr.io/tuna-os/yellowfin:gnome", StorageDrive: "C", DiskSizeGB: 30}
	binding, err := bindNativeInstallPlan(snapshot, plan)
	if err != nil {
		t.Fatal(err)
	}
	if plan.newVolume {
		t.Fatal("the request cannot carry the new-volume choice")
	}
	if !binding.apply(plan).newVolume {
		t.Fatal("a plan bound to the offer must make the new volume")
	}
	// The same letter as an ordinary volume is another plan.
	plain := snapshot
	plain.Storage = []NativeConfigurationStorage{offer}
	plain.Storage[0].NewVolume = false
	if err := binding.unchangedIn(plain, plan); err == nil {
		t.Fatal("an offer that became an ordinary volume must refuse")
	}
	if err := binding.unchangedIn(snapshot, plan); err != nil {
		t.Fatalf("unchanged offer refused: %v", err)
	}
}

func TestNewVolumeRefusal(t *testing.T) {
	cfg := InstallConfig{newVolume: true}
	if err := newVolumeRefusal(cfg, supportPolicyFor("beta", Branding{}, false)); err == nil {
		t.Fatal("outside drive mode the new volume is not offered yet")
	}
	if err := newVolumeRefusal(cfg, supportPolicyFor("alpha", Branding{}, true)); err == nil {
		t.Fatal("alpha supports no BitLocker PC")
	}
	if err := newVolumeRefusal(cfg, supportPolicyFor("beta", Branding{}, true)); err != nil {
		t.Fatalf("drive mode refused: %v", err)
	}
	cfg.ReplaceWindows = true
	if err := newVolumeRefusal(cfg, supportPolicyFor("beta", Branding{}, true)); err == nil {
		t.Fatal("Replace Windows with a new volume is not proven")
	}
	if err := newVolumeRefusal(InstallConfig{}, SupportPolicy{}); err != nil {
		t.Fatalf("an ordinary plan refused: %v", err)
	}
}

func TestInstallEngineMakesNewVolumeBeforePrepare(t *testing.T) {
	platform := &recordingInstallPlatform{newVolume: "F", pipeline: []installPipelineStep{{name: "step"}}}
	engine := &installEngine{platform: platform}
	if err := engine.Run(context.Background(), InstallConfig{StorageDrive: "C", newVolume: true}, func(ProgressEvent) {}); err != nil {
		t.Fatal(err)
	}
	if platform.volumeCalls != 1 || platform.preparedOn != "F" || len(platform.run) != 1 {
		t.Fatalf("calls=%d prepared on %q run=%v", platform.volumeCalls, platform.preparedOn, platform.run)
	}

	ordinary := &recordingInstallPlatform{pipeline: []installPipelineStep{{name: "step"}}}
	if err := (&installEngine{platform: ordinary}).Run(context.Background(), InstallConfig{StorageDrive: "F"}, func(ProgressEvent) {}); err != nil {
		t.Fatal(err)
	}
	if ordinary.volumeCalls != 0 || ordinary.preparedOn != "F" {
		t.Fatalf("an ordinary plan made a volume: calls=%d prepared on %q", ordinary.volumeCalls, ordinary.preparedOn)
	}

	for _, c := range []struct {
		letter string
		err    error
	}{{"", errors.New("refused")}, {"C", nil}, {"", nil}, {"FF", nil}} {
		failed := &recordingInstallPlatform{newVolume: c.letter, newVolumeErr: c.err, pipeline: []installPipelineStep{{name: "step"}}}
		if err := (&installEngine{platform: failed}).Run(context.Background(), InstallConfig{StorageDrive: "C", newVolume: true}, func(ProgressEvent) {}); err == nil {
			t.Fatalf("letter %q, error %v: the install went on", c.letter, c.err)
		}
		if failed.prepared || len(failed.run) != 0 || len(failed.states) != 0 {
			t.Fatalf("letter %q: a failed new volume reached the install: %+v", c.letter, failed)
		}
	}
}

func TestInstallPolicyKeepsTheNewVolumeChoice(t *testing.T) {
	policy := installPolicy{
		systemInfo:    func() SystemInfo { return SystemInfo{BitLockerOn: true, BitLockerState: "on"} },
		checkPlatform: func(InstallConfig) error { return nil },
		checkSpace:    func(context.Context, InstallConfig) error { return nil },
		profiles:      func(string, []ProfileAccount) ([]ProfileAccount, error) { return nil, nil },
	}
	cfg := InstallConfig{Username: "alice", StorageDrive: "C", newVolume: true}
	policy.support = supportPolicyFor("beta", Branding{}, false)
	if _, err := policy.validate(context.Background(), cfg); err == nil {
		t.Fatal("outside drive mode a plan with a new volume must refuse")
	}
	policy.support = supportPolicyFor("beta", Branding{}, true)
	validated, err := policy.validate(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !validated.newVolume {
		t.Fatal("validation dropped the new-volume choice")
	}
}

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustRun(t *testing.T, fx *fixture) {
	t.Helper()
	if err := fx.env.run(); err != nil {
		t.Fatalf("run: %v\nlog:\n%s", err, strings.Join(fx.logs, "\n"))
	}
}

func expectRefusal(t *testing.T, fx *fixture, want string) {
	t.Helper()
	before := map[string][]byte{"vda2": fx.read("vda2"), "vda3": fx.read("vda3")}
	prev, _ := readRecord(filepath.Join(fx.dir, graduationRecordName))
	err := fx.env.run()
	var r refusal
	if !errors.As(err, &r) {
		t.Fatalf("want a refusal, got %v", err)
	}
	if !strings.Contains(r.msg, want) {
		t.Fatalf("refusal %q does not name %q", r.msg, want)
	}
	for name, b := range before {
		if !bytes.Equal(b, fx.read(name)) {
			t.Fatalf("a refusal wrote to %s", name)
		}
	}
	wantState := stateRefused
	if prev != nil && (prev.State == stateFailed || prev.State == stateCopying) {
		wantState = stateFailed
	}
	if rec, _ := readRecord(filepath.Join(fx.dir, graduationRecordName)); rec != nil && rec.State != wantState {
		t.Fatalf("record state %q, want %q", rec.State, wantState)
	}
	for _, c := range fx.tools.calls {
		if strings.HasPrefix(c, "uuid ") || strings.HasPrefix(c, "mount ") {
			t.Fatalf("a refusal ran %q", c)
		}
	}
}

func TestGraduationCopiesVerifiesAndReidentifies(t *testing.T) {
	fx := newFixture(t)
	srcBoot, srcRoot := fx.read("loop0p2"), fx.read("loop0p3")
	mustRun(t, fx)
	rec := fx.record()
	if rec.State != stateGraduated || rec.Filesystem != "xfs" || rec.SourceRootUUID != srcRootFS || rec.SourceBootUUID != srcBootFS {
		t.Fatalf("record %+v", rec)
	}
	if rec.NativeRootUUID == srcRootFS || rec.NativeBootUUID == srcBootFS || !validGUID(rec.NativeRootUUID) {
		t.Fatalf("copies kept the Phase 2 UUIDs: %+v", rec)
	}
	for _, c := range []struct {
		target string
		src    []byte
		uuid   string
	}{{"vda2", srcBoot, rec.NativeBootUUID}, {"vda3", srcRoot, rec.NativeRootUUID}} {
		got := fx.read(c.target)
		if probeFS(bytes.NewReader(got)).UUID != c.uuid {
			t.Fatalf("%s does not carry %s", c.target, c.uuid)
		}
		// Byte for byte the source, apart from the UUID field the fake tool set.
		if !bytes.Equal(got[48:len(c.src)], c.src[48:]) || !bytes.Equal(got[:32], c.src[:32]) {
			t.Fatalf("%s is not a copy of its source", c.target)
		}
	}
	// root.disk does not change: the way back stays.
	if !bytes.Equal(fx.read("loop0p2"), srcBoot) || !bytes.Equal(fx.read("loop0p3"), srcRoot) {
		t.Fatal("the graduation changed root.disk")
	}
	fstab := fx.tools.files[fx.dev("vda3")]["ostree/deploy/default/deploy/abc.0/etc/fstab"]
	if !strings.Contains(fstab, "UUID="+rec.NativeBootUUID+" /boot xfs") ||
		!strings.Contains(fstab, "# comment UUID="+srcBootFS) ||
		!strings.Contains(fstab, "# wootc-graduate: this device stays in root.disk: UUID=abcd-1234 /boot/efi") ||
		!strings.Contains(fstab, "\ntmpfs /tmp tmpfs defaults 0 0\n") {
		t.Fatalf("fstab not updated:\n%s", fstab)
	}
	bls := fx.tools.files[fx.dev("vda2")]["loader.1/entries/ostree-1.conf"]
	if !strings.Contains(bls, "options root=UUID="+rec.NativeRootUUID+" rw ostree=/ostree/boot.1/default/abc/0 boot=UUID="+rec.NativeBootUUID+"\n") {
		t.Fatalf("boot entry not updated:\n%s", bls)
	}
	// The fix-ups happen before the UUIDs change, and root's UUID is last.
	calls := strings.Join(fx.tools.calls, ";")
	if !strings.HasSuffix(calls, "umount vda2;uuid vda2 "+rec.NativeBootUUID+";uuid vda3 "+rec.NativeRootUUID) {
		t.Fatalf("order %s", calls)
	}
}

func TestAlreadyGraduatedIsANoOp(t *testing.T) {
	fx := newFixture(t)
	mustRun(t, fx)
	first := fx.read("vda3")
	fx.tools.calls = nil
	mustRun(t, fx)
	if len(fx.tools.calls) != 0 || !bytes.Equal(first, fx.read("vda3")) {
		t.Fatal("a second armed boot changed a graduated system")
	}
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(fx *fixture)
		want  string
	}{
		{"argument names other partitions", func(fx *fixture) {
			fx.env.Cmdline = strings.Replace(fx.env.Cmdline, bootGUID+","+rootGUID, rootGUID+","+bootGUID, 1)
		}, "other partitions"},
		{"malformed argument", func(fx *fixture) {
			fx.env.Cmdline = strings.Replace(fx.env.Cmdline, bootGUID+","+rootGUID, "sda2", 1)
		}, "two partition GUIDs"},
		{"no receipt", func(fx *fixture) { os.Remove(filepath.Join(fx.dir, roomReceiptName)) }, "linux-room.json"},
		{"target holds a filesystem", func(fx *fixture) {
			writeFile(t, fx.dev("vda3"), xfsImage(t, "12345678-1234-4234-8234-123456789abc", 4*mib, 0))
		}, "not empty"},
		{"target holds the source UUID without a record", func(fx *fixture) {
			writeFile(t, fx.dev("vda3"), xfsImage(t, srcRootFS, 4*mib, 0))
		}, "not empty"},
		{"target has another size", func(fx *fixture) {
			writeFile(t, fx.dev("vda2"), make([]byte, 3*mib))
		}, "bytes"},
		{"GPT names another disk", func(fx *fixture) {
			writeGPT(t, fx.dev("vda"), "11111111-2222-3333-4444-000000000000", []part{
				{msDataType, cGUID, 2048, 16384},
				{linuxPartitionType, bootGUID, 20480, 4096},
				{linuxPartitionType, rootGUID, 26624, 8192},
			}, 36864)
		}, "GPT GUID"},
		{"wrong partition type", func(fx *fixture) {
			writeGPT(t, fx.dev("vda"), diskGUID, []part{
				{msDataType, cGUID, 2048, 16384},
				{linuxPartitionType, bootGUID, 20480, 4096},
				{msDataType, rootGUID, 26624, 8192},
			}, 36864)
		}, "not Linux filesystem"},
		{"partition before C:", func(fx *fixture) {
			writeGPT(t, fx.dev("vda"), diskGUID, []part{
				{msDataType, cGUID, 30000, 4000},
				{linuxPartitionType, bootGUID, 20480, 4096},
				{linuxPartitionType, rootGUID, 26624, 8192},
			}, 36864)
		}, "after the Windows partition"},
		{"kernel partition is not the GPT entry", func(fx *fixture) {
			os.WriteFile(filepath.Join(fx.root, "sys/devices/pci/vda/vda3/start"), []byte("26625"), 0o644)
		}, "is not GPT entry"},
		{"corrupt GPT", func(fx *fixture) {
			f, _ := os.OpenFile(fx.dev("vda"), os.O_WRONLY, 0)
			f.WriteAt([]byte{0x77}, 1024+20)
			f.Close()
		}, "CRC"},
		{"source larger than target", func(fx *fixture) {
			writeFile(t, fx.dev("loop0p3"), xfsImage(t, srcRootFS, 5*mib, 0xc0))
		}, "does not fit"},
		{"no /boot in root.disk (composefs)", func(fx *fixture) {
			writeFile(t, fx.dev("loop0p2"), vfatImage(mib))
		}, "/boot candidates"},
		{"root= names no partition of root.disk", func(fx *fixture) {
			fx.env.Cmdline = strings.Replace(fx.env.Cmdline, "root=UUID="+srcRootFS, "root=UUID=0f0f0f0f-2222-4222-8222-000000000000", 1)
		}, "carries the root filesystem"},
		{"corrupt record", func(fx *fixture) {
			writeFile(t, filepath.Join(fx.dir, graduationRecordName), []byte(`{"schemaVersion":1,"state":"maybe"}`))
		}, "invalid identity"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newFixture(t)
			c.setup(fx)
			expectRefusal(t, fx, c.want)
		})
	}
}

func TestBlkidSignatureOnlyToleratesTheRecordedFilesystem(t *testing.T) {
	// probeFS does not know every blkid type (LVM2_member, BitLocker, ...),
	// so a record must not make an arbitrary blkid signature ours.
	fx := newFixture(t)
	fx.tools.sigType = "LVM2_member"
	plan := graduationRecord{State: stateFailed, BootPartitionGUID: bootGUID, RootPartitionGUID: rootGUID,
		Filesystem: "xfs", SourceBootUUID: srcBootFS, SourceRootUUID: srcRootFS,
		NativeBootUUID: "0b0b0b0b-9999-4999-8999-999999999999", NativeRootUUID: "0f0f0f0f-9999-4999-8999-999999999999"}
	if err := writeRecord(plainWrite, filepath.Join(fx.dir, graduationRecordName), plan); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, fx, "holds a LVM2_member signature")

	// Even when a prior record says copying, recoverInterrupted must not wipe
	// a partition carrying a foreign blkid signature.
	fxCopying := newFixture(t)
	fxCopying.tools.sigType = "LVM2_member"
	copyingPlan := plan
	copyingPlan.State = stateCopying
	if err := writeRecord(plainWrite, filepath.Join(fxCopying.dir, graduationRecordName), copyingPlan); err != nil {
		t.Fatal(err)
	}
	beforeBoot, beforeRoot := fxCopying.read("vda2"), fxCopying.read("vda3")
	if err := fxCopying.env.run(); err == nil || !strings.Contains(err.Error(), "holds a LVM2_member signature") {
		t.Fatalf("copying record with foreign signature: %v", err)
	}
	if !bytes.Equal(beforeBoot, fxCopying.read("vda2")) || !bytes.Equal(beforeRoot, fxCopying.read("vda3")) {
		t.Fatal("refusal with copying record wiped a foreign partition")
	}

	// A refused record wrote nothing, so it does not tolerate any blkid signature.
	fxRefused := newFixture(t)
	fxRefused.tools.sigType = "xfs"
	refusedPlan := plan
	refusedPlan.State = stateRefused
	if err := writeRecord(plainWrite, filepath.Join(fxRefused.dir, graduationRecordName), refusedPlan); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, fxRefused, "holds a xfs signature")

	// The recorded filesystem of this program's own earlier copy is tolerated,
	// including per-partition BootFilesystem vs Filesystem.
	fx2 := newFixture(t)
	writeFile(t, fx2.dev("loop0p2"), ext4Image(t, srcBootFS, mib, 0xb0))
	fx2.tools.sigTypes = map[string]string{fx2.dev("vda2"): "ext4", fx2.dev("vda3"): "xfs"}
	mixedPlan := copyingPlan
	mixedPlan.BootFilesystem = "ext4"
	if err := writeRecord(plainWrite, filepath.Join(fx2.dir, graduationRecordName), mixedPlan); err != nil {
		t.Fatal(err)
	}
	mustRun(t, fx2)
	if rec := fx2.record(); rec == nil || rec.State != stateGraduated {
		t.Fatalf("the recorded filesystem was not tolerated: %+v", rec)
	}
}

func TestResumeOverwritesOnlyOurOwnRecordedPartialCopy(t *testing.T) {
	fx := newFixture(t)
	// A power loss after the first MiB of root: the record says copying.
	partial := append(fx.read("loop0p3")[:mib], bytes.Repeat([]byte{0x5a}, 3*mib)...)
	writeFile(t, fx.dev("vda3"), partial)
	plan := graduationRecord{State: stateCopying, BootPartitionGUID: bootGUID, RootPartitionGUID: rootGUID,
		Filesystem: "xfs", SourceBootUUID: srcBootFS, SourceRootUUID: srcRootFS,
		NativeBootUUID: "0b0b0b0b-9999-4999-8999-999999999999", NativeRootUUID: "0f0f0f0f-9999-4999-8999-999999999999"}
	if err := writeRecord(plainWrite, filepath.Join(fx.dir, graduationRecordName), plan); err != nil {
		t.Fatal(err)
	}
	mustRun(t, fx)
	rec := fx.record()
	if rec.State != stateGraduated || rec.NativeRootUUID != plan.NativeRootUUID {
		t.Fatalf("resume did not finish with the planned UUIDs: %+v", rec)
	}
}

func TestInterruptedCopyIsClearedOnTheNextPhase2Boot(t *testing.T) {
	fx := newFixture(t)
	writeFile(t, fx.dev("vda3"), xfsImage(t, srcRootFS, 4*mib, 0xc0)) // a duplicate of the Phase 2 root
	plan := graduationRecord{State: stateCopying, BootPartitionGUID: bootGUID, RootPartitionGUID: rootGUID,
		Filesystem: "xfs", SourceBootUUID: srcBootFS, SourceRootUUID: srcRootFS,
		NativeBootUUID: "0b0b0b0b-9999-4999-8999-999999999999", NativeRootUUID: "0f0f0f0f-9999-4999-8999-999999999999"}
	writeRecord(plainWrite, filepath.Join(fx.dir, graduationRecordName), plan)
	fx.env.Cmdline = strings.Replace(fx.env.Cmdline, " wootc.graduate="+bootGUID+","+rootGUID, "", 1)
	mustRun(t, fx)
	if sig := probeFS(bytes.NewReader(fx.read("vda3"))); sig.Type != "" {
		t.Fatalf("the partial copy is still recognisable: %+v", sig)
	}
	if rec := fx.record(); rec.State != stateFailed {
		t.Fatalf("state %s", rec.State)
	}
	if !bytes.Equal(fx.read("loop0p3"), xfsImage(t, srcRootFS, 3*mib, 0xc0)) {
		t.Fatal("recovery touched root.disk")
	}
}

func TestPlainPhase2BootWithoutRecordDoesNothing(t *testing.T) {
	fx := newFixture(t)
	fx.env.Cmdline = strings.Replace(fx.env.Cmdline, " wootc.graduate="+bootGUID+","+rootGUID, "", 1)
	before := fx.read("vda3")
	mustRun(t, fx)
	if !bytes.Equal(before, fx.read("vda3")) || len(fx.tools.calls) != 0 {
		t.Fatal("a plain Phase 2 boot touched the partitions")
	}
}

func TestFailureAfterCopyClearsBothCopiesAndRecordsFailed(t *testing.T) {
	fx := newFixture(t)
	fx.tools.failUUID = fx.dev("vda3")
	if err := fx.env.run(); err == nil {
		t.Fatal("a failed UUID change reported success")
	}
	if rec := fx.record(); rec.State != stateFailed || rec.Reason == "" {
		t.Fatalf("record %+v", rec)
	}
	for _, n := range []string{"vda2", "vda3"} {
		if sig := probeFS(bytes.NewReader(fx.read(n))); sig.Type != "" {
			t.Fatalf("%s is still recognisable after the failure: %+v", n, sig)
		}
	}
	// A new attempt may reuse the cleared partitions.
	fx.tools.failUUID = ""
	mustRun(t, fx)
	if fx.record().State != stateGraduated {
		t.Fatal("retry after a failure did not graduate")
	}
}

func TestVerificationReadsTheCopyBack(t *testing.T) {
	fx := newFixture(t)
	beforeVerify = func(dst string) {
		f, _ := os.OpenFile(dst, os.O_WRONLY, 0)
		f.WriteAt([]byte{0x01}, 4096+7)
		f.Close()
	}
	defer func() { beforeVerify = func(string) {} }()
	err := fx.env.run()
	if err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("a changed copy verified: %v", err)
	}
	if fx.record().State != stateFailed {
		t.Fatal("a failed verification was not recorded")
	}
}

// Run 47502546559 (yellowfin): ext4 /boot and xfs root. Each copy keeps its
// type, and each gets its UUID from the tool of its type.
func TestGraduationCopiesAMixedExt4BootAndXfsRoot(t *testing.T) {
	fx := newFixture(t)
	writeFile(t, fx.dev("loop0p2"), ext4Image(t, srcBootFS, mib, 0xb0))
	mustRun(t, fx)
	rec := fx.record()
	if rec.State != stateGraduated || rec.BootFilesystem != "ext4" || rec.Filesystem != "xfs" {
		t.Fatalf("record %+v", rec)
	}
	boot := probeFS(bytes.NewReader(fx.read("vda2")))
	if boot.Type != "ext4" || boot.UUID != rec.NativeBootUUID {
		t.Fatalf("the /boot copy is %+v", boot)
	}
	if root := probeFS(bytes.NewReader(fx.read("vda3"))); root.Type != "xfs" || root.UUID != rec.NativeRootUUID {
		t.Fatalf("the root copy is %+v", root)
	}
}

func TestMissingUUIDToolRefusesBeforeAnyWrite(t *testing.T) {
	fx := newFixture(t)
	writeFile(t, fx.dev("loop0p2"), ext4Image(t, srcBootFS, mib, 0xb0))
	fx.tools.missing = map[string]bool{"ext4": true}
	expectRefusal(t, fx, "cannot give a ext4 copy a new UUID")
}

// A refusal leaves its reason in the record, for Windows and the E2E.
func TestRefusalIsRecordedWithItsReason(t *testing.T) {
	fx := newFixture(t)
	writeFile(t, fx.dev("vda3"), xfsImage(t, "12345678-1234-4234-8234-123456789abc", 4*mib, 0))
	if err := fx.env.run(); err == nil {
		t.Fatal("not refused")
	}
	rec := fx.record()
	if rec == nil || rec.State != stateRefused || !strings.Contains(rec.Reason, "not empty") ||
		rec.BootPartitionGUID != bootGUID || rec.RootPartitionGUID != rootGUID {
		t.Fatalf("record %+v", rec)
	}
	// A refused record proves nothing was written: it never lets a later
	// attempt overwrite a partition it did not write.
	if err := fx.env.run(); err == nil {
		t.Fatal("a refused record allowed an overwrite")
	}
}

// A refusal while a copy is recorded as interrupted clears that copy first:
// it may carry the UUID of the Phase 2 root.
func TestRefusalOverAnInterruptedCopyClearsIt(t *testing.T) {
	fx := newFixture(t)
	writeFile(t, fx.dev("vda3"), xfsImage(t, srcRootFS, 4*mib, 0xc0))
	plan := graduationRecord{State: stateCopying, BootPartitionGUID: bootGUID, RootPartitionGUID: rootGUID,
		Filesystem: "xfs", SourceBootUUID: srcBootFS, SourceRootUUID: srcRootFS,
		NativeBootUUID: "0b0b0b0b-9999-4999-8999-999999999999", NativeRootUUID: "0f0f0f0f-9999-4999-8999-999999999999"}
	writeRecord(plainWrite, filepath.Join(fx.dir, graduationRecordName), plan)
	writeFile(t, fx.dev("loop0p3"), xfsImage(t, srcRootFS, 5*mib, 0xc0)) // now too large: refused
	if err := fx.env.run(); err == nil {
		t.Fatal("not refused")
	}
	if sig := probeFS(bytes.NewReader(fx.read("vda3"))); sig.Type != "" {
		t.Fatalf("the interrupted copy is still recognisable: %+v", sig)
	}
	if rec := fx.record(); rec.State != stateFailed {
		t.Fatalf("state %s", rec.State)
	}
}

// A refusal after an earlier failed copy updates the reason without turning
// "failed" into "refused", so ours() still recognises leftover signatures on
// the next attempt.
func TestRefusalAfterFailedCopyKeepsFailedStateSoRetrySucceeds(t *testing.T) {
	fx := newFixture(t)
	fx.tools.failUUID = fx.dev("vda3")
	if err := fx.env.run(); err == nil {
		t.Fatal("a failed UUID change reported success")
	}
	failedRec := fx.record()
	if failedRec == nil || failedRec.State != stateFailed {
		t.Fatalf("record %+v", failedRec)
	}

	// Simulate a leftover mirror signature from the failed copy, followed by an
	// unrelated refusal before any write.
	fx.tools.failUUID = ""
	fx.tools.calls = nil
	fx.tools.sigTypes = map[string]string{fx.dev("vda3"): "xfs"}
	origRoot := fx.read("loop0p3")
	writeFile(t, fx.dev("loop0p3"), xfsImage(t, srcRootFS, 5*mib, 0xc0))
	expectRefusal(t, fx, "does not fit")

	afterRefusal := fx.record()
	if afterRefusal == nil || afterRefusal.State != stateFailed || !strings.Contains(afterRefusal.Reason, "does not fit") {
		t.Fatalf("record %+v", afterRefusal)
	}
	if afterRefusal.NativeBootUUID != failedRec.NativeBootUUID || afterRefusal.NativeRootUUID != failedRec.NativeRootUUID {
		t.Fatalf("planned UUIDs lost: %+v vs %+v", afterRefusal, failedRec)
	}

	// Once the unrelated refusal clears, the retry still recognises the leftover
	// signature as ours and finishes with the planned UUIDs.
	writeFile(t, fx.dev("loop0p3"), origRoot)
	mustRun(t, fx)
	final := fx.record()
	if final == nil || final.State != stateGraduated || final.NativeRootUUID != failedRec.NativeRootUUID {
		t.Fatalf("retry after refusal did not graduate with planned UUIDs: %+v", final)
	}
}

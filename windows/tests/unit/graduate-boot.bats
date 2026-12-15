#!/usr/bin/env bats
# "Replace Windows", stage 3 (media-writer#35): the boot side of the move from
# root.disk to the partitions that stage 1 set aside.
#   - wootc-graduate.service runs the static payload/graduate binary after the
#     attach and before anything mounts or checks root (its own Go tests cover
#     the copy, the identity checks and the refusals);
#   - the attach hook tells it which loop device holds root.disk;
#   - a native boot (wootc.host_uuid= without loop=) mounts only the Windows
#     volume, so the User Data Bridge and wootc-esp-sync keep working;
#   - the deployer builds the binary and puts it into the Phase 2 initrd.

setup() {
    REPO_ROOT="$(cd "$BATS_TEST_DIRNAME/../.." && pwd)"
    D="$REPO_ROOT/platform/dracut/99wootc-boot"
    HOOK="$D/wootc-attach-loop.sh"
    T="$BATS_TEST_TMPDIR"
    export CALLS="$T/calls"
    : > "$CALLS"
}

unit_value() { # <unit> <key> — every value of the key, one per line
    sed -n "s/^$2=//p" "$1"
}

@test "the graduate unit runs after the attach and before root is checked or mounted" {
    U="$D/wootc-graduate.service"
    unit_value "$U" After | grep -qw wootc-attach.service
    for before in sysroot.mount systemd-fsck-root.service initrd-root-fs.target; do
        unit_value "$U" Before | grep -qw "$before"
    done
    [ "$(unit_value "$U" ExecStart)" = /usr/lib/wootc/wootc-graduate ]
    [ "$(unit_value "$U" TimeoutStartSec)" = infinity ]
    # Only on a Phase 2 boot with root.disk attached; never on a native boot.
    [ "$(unit_value "$U" ConditionKernelCommandLine)" = loop ]
    [ "$(unit_value "$U" ConditionPathExists)" = /run/wootc-loop-device ]
    # A failed move must not take the boot down with it.
    run grep -E '^(Requires|BindsTo|OnFailure)=' "$U"
    [ "$status" -ne 0 ]
}

@test "the attach unit starts on a Phase 2 boot and on a native boot" {
    run unit_value "$D/wootc-attach.service" ConditionKernelCommandLine
    [ "$output" = $'|loop\n|wootc.host_uuid' ]
}

sandbox() { # <block-device>
    mkdir -p "$T/bin" "$T/by-uuid" "$T/run/initramfs/wootc-host/wootc/disks"
    : > "$T/run/initramfs/wootc-host/wootc/disks/root.disk"
    ln -s "$1" "$T/by-uuid/abcd1234ef"
    ln -s "$1" "$T/by-uuid/0a1b2c3d-4e5f"
    sed -e "s|/dev/console|/dev/stderr|g" -e "s|/dev/kmsg|/dev/null|g" \
        -e "s|/dev/disk/by-uuid|$T/by-uuid|g" -e "s|/run/|$T/run/|g" \
        -e "s|/proc/cmdline|$T/cmdline|g" -e "s|/proc/sys/kernel/modprobe|$T/kernel-modprobe|g" \
        -e "s|/lib/dracut-lib.sh|$T/absent/dracut-lib.sh|g" "$HOOK" > "$T/hook.sh"
    for tool in mountpoint mount losetup blockdev udevadm blkid; do
        printf '#!/bin/sh\nprintf "%s %%s\\n" "$*" >> "$CALLS"\n' "$tool" > "$T/bin/$tool"
        chmod +x "$T/bin/$tool"
    done
    printf '#!/bin/sh\nexit 1\n' > "$T/bin/mountpoint"
    printf '#!/bin/sh\necho /dev/loop7\n' > "$T/bin/losetup"
}

block_device() {
    local d
    for d in /dev/loop0 /dev/sda /dev/vda /dev/nvme0n1; do
        [ -b "$d" ] && { echo "$d"; return 0; }
    done
    return 1
}

@test "behavioral: a Phase 2 attach records the loop device for wootc-graduate" {
    command -v dash >/dev/null || skip "dash unavailable"
    blk=$(block_device) || skip "no block device to stand in for the host NTFS"
    sandbox "$blk"
    printf 'root=UUID=0a1b2c3d-4e5f loop=/wootc/disks/root.disk wootc.host_uuid=abcd1234ef\n' > "$T/cmdline"
    run env PATH="$T/bin:$PATH" dash "$T/hook.sh"
    [ "$status" -eq 0 ]
    [ "$(cat "$T/run/wootc-loop-device")" = /dev/loop7 ]
}

@test "behavioral: a native boot mounts the Windows volume and attaches nothing" {
    command -v dash >/dev/null || skip "dash unavailable"
    blk=$(block_device) || skip "no block device to stand in for the host NTFS"
    sandbox "$blk"
    printf 'root=UUID=0a1b2c3d-4e5f rw wootc.host_uuid=abcd1234ef\n' > "$T/cmdline"
    run env PATH="$T/bin:$PATH" dash "$T/hook.sh"
    [ "$status" -eq 0 ]
    echo "$output" | grep -q 'native boot'
    grep -q "^mount -t ntfs3 .* $T/run/initramfs/wootc-host$" "$CALLS"
    run grep -q '^losetup' "$CALLS"
    [ "$status" -ne 0 ]
    [ ! -e "$T/run/wootc-loop-device" ]
}

@test "behavioral: without wootc.host_uuid= the attach still refuses" {
    command -v dash >/dev/null || skip "dash unavailable"
    blk=$(block_device) || skip "no block device to stand in for the host NTFS"
    sandbox "$blk"
    printf 'root=UUID=0a1b2c3d-4e5f loop=/wootc/disks/root.disk\n' > "$T/cmdline"
    run env PATH="$T/bin:$PATH" dash "$T/hook.sh"
    [ "$status" -eq 1 ]
    echo "$output" | grep -q 'EXIT: missing kernel args'
}

@test "behavioral: the Phase 2 overlay carries wootc-graduate and wires its unit" {
    src="$T/src"
    mkdir -p "$src" "$T/ovl"
    for f in wootc-attach.service wootc-attach-loop.sh wootc-stage-shutdown.sh wootc-umount-host.sh wootc-graduate.service; do
        cp "$D/$f" "$src/"
    done
    printf '#!/bin/sh\n' > "$src/wootc-graduate"
    chmod +x "$src/wootc-graduate"
    sed "s|/usr/lib/wootc/99wootc-boot|$src|g" "$REPO_ROOT/payload/deployer/phase2-overlay.sh" > "$T/overlay.sh"
    run bash -c "log() { echo \"LOG: \$*\"; }; err() { echo \"ERR: \$*\" >&2; }; source '$T/overlay.sh'; stage_wootc_overlay '$T/ovl'"
    [ "$status" -eq 0 ]
    [ -x "$T/ovl/usr/lib/wootc/wootc-graduate" ]
    cmp "$D/wootc-graduate.service" "$T/ovl/usr/lib/systemd/system/wootc-graduate.service"
    [ "$(readlink "$T/ovl/usr/lib/systemd/system/initrd-root-device.target.wants/wootc-graduate.service")" = ../wootc-graduate.service ]
}

@test "behavioral: without the binary the overlay still builds, and says so" {
    src="$T/src"
    mkdir -p "$src" "$T/ovl"
    for f in wootc-attach.service wootc-attach-loop.sh wootc-stage-shutdown.sh wootc-umount-host.sh wootc-graduate.service; do
        cp "$D/$f" "$src/"
    done
    sed "s|/usr/lib/wootc/99wootc-boot|$src|g" "$REPO_ROOT/payload/deployer/phase2-overlay.sh" > "$T/overlay.sh"
    run bash -c "log() { echo \"LOG: \$*\"; }; err() { echo \"ERR: \$*\" >&2; }; source '$T/overlay.sh'; stage_wootc_overlay '$T/ovl'"
    [ "$status" -eq 0 ]
    echo "$output" | grep -q 'no wootc-graduate'
    [ ! -e "$T/ovl/usr/lib/systemd/system/initrd-root-device.target.wants/wootc-graduate.service" ]
}

@test "the deployer image builds the static binary into the 99wootc-boot tree" {
    CF="$REPO_ROOT/payload/deployer/Containerfile"
    grep -q 'CGO_ENABLED=0 go build .* -o /wootc-graduate' "$CF"
    grep -q '^COPY --from=gobuilder /wootc-graduate /usr/lib/wootc/99wootc-boot/wootc-graduate$' "$CF"
    # The tree copy must come first, or it would not matter where the binary went.
    [ "$(grep -n '^COPY platform/dracut/99wootc-boot ' "$CF" | cut -d: -f1)" -lt \
      "$(grep -n '^COPY --from=gobuilder /wootc-graduate ' "$CF" | cut -d: -f1)" ]
    grep -q 'inst /usr/lib/wootc/99wootc-boot/wootc-graduate$' "$REPO_ROOT/payload/deployer/module-setup.sh"
    grep -q 'inst /usr/lib/wootc/99wootc-boot/wootc-graduate.service$' "$REPO_ROOT/payload/deployer/module-setup.sh"
}

# Stage 4 ("Remove Windows", #35): the /var move runs in the native
# initramfs from the same binary, and the installed system carries the
# engine and the unit that counts boots and continues a confirmed removal.
@test "the /var move runs after the root device and before root is checked or mounted" {
    U="$D/wootc-varmove.service"
    unit_value "$U" After | grep -qw initrd-root-device.target
    for before in sysroot.mount systemd-fsck-root.service initrd-root-fs.target; do
        unit_value "$U" Before | grep -qw "$before"
    done
    [ "$(unit_value "$U" ExecStart)" = "/usr/lib/wootc/wootc-graduate var-move" ]
    [ "$(unit_value "$U" ConditionKernelCommandLine)" = wootc.varmove ]
    run grep -E '^(Requires|BindsTo|OnFailure)=' "$U"
    [ "$status" -ne 0 ]
}

@test "behavioral: the overlay wires the /var move beside the graduation" {
    src="$T/src"
    mkdir -p "$src" "$T/ovl"
    for f in wootc-attach.service wootc-attach-loop.sh wootc-stage-shutdown.sh wootc-umount-host.sh wootc-graduate.service wootc-varmove.service; do
        cp "$D/$f" "$src/"
    done
    printf '#!/bin/sh\n' > "$src/wootc-graduate"; chmod +x "$src/wootc-graduate"
    sed "s|/usr/lib/wootc/99wootc-boot|$src|g" "$REPO_ROOT/payload/deployer/phase2-overlay.sh" > "$T/overlay.sh"
    run bash -c "log() { :; }; err() { :; }; dso_closure() { return 1; }; source '$T/overlay.sh'; stage_wootc_overlay '$T/ovl'"
    [ "$status" -eq 0 ]
    cmp "$D/wootc-varmove.service" "$T/ovl/usr/lib/systemd/system/wootc-varmove.service"
    [ "$(readlink "$T/ovl/usr/lib/systemd/system/initrd-root-device.target.wants/wootc-varmove.service")" = ../wootc-varmove.service ]
}

@test "a composefs system mounts the /var partition before bootc binds the stateroot /var" {
    U="$D/wootc-cfs-var.service"
    unit_value "$U" After | grep -qw sysroot.mount
    unit_value "$U" After | grep -qw wootc-varmove.service
    unit_value "$U" Before | grep -qw bootc-root-setup.service
    unit_value "$U" Before | grep -qw initrd-root-fs.target
    [ "$(unit_value "$U" ExecStart)" = "/usr/lib/wootc/wootc-graduate cfs-var" ]
    [ "$(unit_value "$U" ConditionPathIsDirectory)" = /sysroot/state/os/default/var ]
    # The home folders are in /var: a failed mount must stop the boot.
    [ "$(unit_value "$U" RequiredBy)" = initrd-root-fs.target ]
    grep -q 'inst /usr/lib/wootc/99wootc-boot/wootc-cfs-var.service$' "$REPO_ROOT/payload/deployer/module-setup.sh"
    src="$T/src"
    mkdir -p "$src" "$T/ovl"
    for f in wootc-attach.service wootc-attach-loop.sh wootc-stage-shutdown.sh wootc-umount-host.sh wootc-graduate.service wootc-varmove.service wootc-cfs-var.service; do
        cp "$D/$f" "$src/"
    done
    printf '#!/bin/sh\n' > "$src/wootc-graduate"; chmod +x "$src/wootc-graduate"
    sed "s|/usr/lib/wootc/99wootc-boot|$src|g" "$REPO_ROOT/payload/deployer/phase2-overlay.sh" > "$T/overlay.sh"
    run bash -c "log() { :; }; err() { :; }; dso_closure() { return 1; }; source '$T/overlay.sh'; stage_wootc_overlay '$T/ovl'"
    [ "$status" -eq 0 ]
    cmp "$U" "$T/ovl/usr/lib/systemd/system/wootc-cfs-var.service"
    [ "$(readlink "$T/ovl/usr/lib/systemd/system/initrd-root-fs.target.requires/wootc-cfs-var.service")" = ../wootc-cfs-var.service ]
}

@test "the installed system gets the stage 4 engine and its unit" {
    grep -q 'install -D -m755 /usr/lib/wootc/99wootc-boot/wootc-graduate' "$REPO_ROOT/payload/deployer/deploy.sh"
    grep -q 'multi-user.target.wants/wootc-remove-windows.service' "$REPO_ROOT/payload/deployer/deploy.sh"
    grep -q 'inst /usr/lib/wootc/migration/wootc-remove-windows.service$' "$REPO_ROOT/payload/deployer/module-setup.sh"
    U="$REPO_ROOT/payload/migration/wootc-remove-windows.service"
    [ "$(unit_value "$U" ExecStart)" = "/var/usrlocal/bin/wootc-graduate remove-windows boot" ]
    # Without Windows the kernel refresh still runs.
    run grep -E '^Requires=.*wootc-host-bind' "$REPO_ROOT/payload/migration/wootc-esp-sync.service"
    [ "$status" -ne 0 ]
}

@test "behavioral: the overlay carries a runnable e2fsprogs closure for an ext4 /boot" {
    # Runs 47502546559 and 47516625850 (yellowfin): ext4 /boot, an initrd
    # without tune2fs. bash stands in for both tools: it is a real dynamic
    # binary, so the closure and the loader are real and the run check runs.
    command -v ldd >/dev/null || skip "ldd unavailable"
    src="$T/src"; bin="$T/bin"
    mkdir -p "$src" "$T/ovl" "$bin"
    for f in wootc-attach.service wootc-attach-loop.sh wootc-stage-shutdown.sh wootc-umount-host.sh wootc-graduate.service; do
        cp "$D/$f" "$src/"
    done
    printf '#!/bin/sh\n' > "$src/wootc-graduate"; chmod +x "$src/wootc-graduate"
    cp "$(type -P bash)" "$bin/tune2fs"; cp "$(type -P bash)" "$bin/e2fsck"
    sed "s|/usr/lib/wootc/99wootc-boot|$src|g" "$REPO_ROOT/payload/deployer/phase2-overlay.sh" > "$T/overlay.sh"
    # The deployer's own shell options and ERR trap (deploy.sh).
    run bash -c "set -Eeuo pipefail; trap 'echo ABORT; exit 9' ERR; log() { echo \"LOG: \$*\"; }; err() { echo \"ERR: \$*\" >&2; }; PATH='$bin':\$PATH; source '$REPO_ROOT/payload/deployer/initramfs-lib.sh'; source '$T/overlay.sh'; stage_wootc_overlay '$T/ovl'; echo staged-ok"
    [ "$status" -eq 0 ]
    echo "$output" | grep -qx staged-ok
    ! echo "$output" | grep -q ABORT
    tools="$T/ovl/usr/lib/wootc/graduate-tools"
    [ -x "$tools/tune2fs" ] && [ -x "$tools/e2fsck" ] && [ -L "$tools/lib/ld.so" ]
    ls "$tools"/lib/libc.so* >/dev/null
    "$tools/lib/ld.so" --library-path "$tools/lib" "$tools/tune2fs" -c 'echo closure-runs' | grep -qx closure-runs
    # Nothing at a path of the base initrd.
    [ ! -e "$T/ovl/usr/sbin" ] && [ ! -e "$T/ovl/usr/lib64" ] && [ ! -e "$T/ovl/usr/bin" ]
}

@test "the deployer initramfs carries e2fsck and tune2fs for that closure" {
    grep -Eq '^[[:space:]]*inst_multiple -o e2fsck tune2fs$' "$REPO_ROOT/payload/deployer/module-setup.sh"
}

@test "a regenerated initramfs carries the UUID tools of each filesystem" {
    grep -Eq '^[[:space:]]*inst_multiple -o xfs_db xfs_admin e2fsck tune2fs btrfstune$' "$D/module-setup.sh"
}

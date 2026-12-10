# shellcheck shell=bash
# Source-only: "Remove Windows", stage 4 of "Replace Windows" (#35).
#
# After stage 3 (lib/linux-graduation.sh) left Windows booted with Linux in
# its own partitions, this:
#   1. starts the native entry and, in Linux, runs the same engine command
#      that the Linux app runs after its dialog, in E2E drive mode (no wait
#      for 3 boots and 24 hours): wootc-graduate remove-windows run --confirm;
#   2. restarts; from then on wootc-remove-windows.service continues on each
#      boot by itself (delete Windows, make /var, move /var in the initramfs,
#      grow root, clean up), restarting when a step needs it, exactly as on a
#      person's PC; the harness only waits for the stage record to say done;
#   3. holds the result to its claims (windows-removed, windows-removed-boot,
#      windows-removed-files, windows-removed-space), restarts once more and
#      checks that Linux comes back (no Windows to return to).
# Returns non-zero only when no Linux could be reached; every other failure
# is a recorded product failure. The run ends in Linux.
#
# Callers provide the run's QGA helpers, the result API, ARTIFACT_DIR,
# SCRIPT_DIR, RUN_ID and USERDATA_PATH, with Windows booted after stage 3.

RW_ENGINE=/var/usrlocal/bin/wootc-graduate

# rw_linux_sh <script> — run a shell script in the Linux guest as root.
rw_linux_sh() {
    WOOTC_QGA_CALL_TIMEOUT="${2:-120}" qga_call exec /bin/sh -c "$1" 2>/dev/null | tr -d '\r'
}

# rw_wait_linux <label> <seconds> — wait for a Linux agent (no Windows now).
rw_wait_linux() {
    local deadline
    deadline=$(deadline_in "$2")
    while ! past_deadline "$deadline"; do
        if qga_linux_probe; then return 0; fi
        if qga_windows_probe; then
            product_fail "$1: Windows started, but stage 4 puts Linux first"
            return 2
        fi
        sleep 10
    done
    infra_fail "$1: no Linux agent within $(($2 / 60)) minutes"
    return 1
}

rw_stage() {
    rw_linux_sh "python3 -c 'import json; print(json.load(open(\"/var/lib/wootc/remove-windows.json\")).get(\"stage\",\"\"))' 2>/dev/null"
}

remove_windows_check() {
    local guid="$1" root="$2" out rc=0 stage="" deadline last=""
    step "Remove Windows: deleting Windows and giving its space to Linux (stage 4)..."
    if [ ! -s "$ARTIFACT_DIR/linux-graduation.json" ] \
        || ! python3 "$SCRIPT_DIR/linux-graduation-check.py" graduated \
            "$ARTIFACT_DIR/linux-graduation.json" "$ARTIFACT_DIR/linux-graduation-room.json" >/dev/null 2>&1; then
        product_fail "Remove Windows: stage 3 did not graduate, so stage 4 cannot run"
        return 0
    fi

    # 1. Native boot, then the engine command of the dialog.
    if ! graduation_restart_into_linux "$guid" "$root"; then
        infra_fail "Remove Windows: BCD bootsequence was not set to $guid"
        return 0
    fi
    qga_wait_down "Remove Windows boot" 300 || return 1
    rw_wait_linux "Remove Windows boot" 900 || { rc=$?; [ "$rc" -eq 2 ] && return 0; return 1; }
    out=$(rw_linux_sh "WOOTC_E2E_DRIVE=1 $RW_ENGINE remove-windows status --e2e; WOOTC_E2E_DRIVE=1 $RW_ENGINE remove-windows run --confirm --e2e 2>&1; echo EXIT=\$?" 1800)
    printf '%s\n' "$out" | tail -15 | sed 's/^/    remove-windows: /'
    if ! printf '%s' "$out" | grep -qx 'EXIT=10'; then
        product_fail "Remove Windows: the engine did not reach its first restart (exit 10)"
        rw_linux_sh "cat /var/lib/wootc/remove-windows.json" > "$ARTIFACT_DIR/remove-windows-state.json" || true
        return 0
    fi

    # 2. Restart; the service continues on every boot and restarts by itself.
    WOOTC_QGA_CALL_TIMEOUT=5 qga_call exec /bin/sh -c 'systemctl reboot || systemctl reboot -ff' 2>/dev/null || true
    sleep 30
    deadline=$(deadline_in 3600)
    while ! past_deadline "$deadline"; do
        if qga_linux_probe; then
            stage=$(rw_stage || true)
            if [ -n "$stage" ] && [ "$stage" != "$last" ]; then
                info "Remove Windows: stage $stage"
                last=$stage
            fi
            [ "$stage" = "done" ] && break
            # A step that refused stops the service's progress: say why.
            if rw_linux_sh "systemctl is-failed --quiet wootc-remove-windows.service && echo failed" | grep -qx failed; then
                break
            fi
        elif qga_windows_probe; then
            product_fail "Remove Windows: Windows started during stage 4"
            return 0
        fi
        sleep 20
    done
    rw_linux_sh "cat /var/lib/wootc/remove-windows.json" > "$ARTIFACT_DIR/remove-windows-state.json" || true
    rw_linux_sh "journalctl -b -u wootc-remove-windows --no-pager | tail -40" | sed 's/^/    service: /' | tail -40
    if [ "$stage" != "done" ]; then
        sed 's/^/    state: /' "$ARTIFACT_DIR/remove-windows-state.json" 2>/dev/null | head -40
        product_fail "Remove Windows: stage 4 stopped at '${stage:-unknown}'"
        return 0
    fi

    # 3. The claims.
    rw_observe "$ARTIFACT_DIR/remove-windows-observed.txt"
    sed 's/^/    observed: /' "$ARTIFACT_DIR/remove-windows-observed.txt"
    if out=$(python3 "$SCRIPT_DIR/remove-windows-check.py" "$ARTIFACT_DIR/remove-windows-observed.txt" \
            "$ARTIFACT_DIR/remove-windows-state.json" "$ARTIFACT_DIR/linux-graduation-room.json" "$RUN_ID" 2>&1); then
        product_pass windows-removed "Remove Windows: C:, the MSR and WinRE are gone, and so are the Windows boot entry and EFI\\Microsoft"
        product_pass windows-removed-files "Remove Windows: the Windows Documents file is in the Linux home folder"
        product_pass windows-removed-space "Remove Windows: /var (and /var/home) is the partition that took the space of C:"
    else
        printf '%s\n' "$out" | sed 's/^/    remove-windows: /'
        product_fail "Remove Windows: the result does not match its claims"
    fi
    # Linux must come back by itself: nothing else is left to start.
    WOOTC_QGA_CALL_TIMEOUT=5 qga_call exec /bin/sh -c 'systemctl reboot || systemctl reboot -ff' 2>/dev/null || true
    sleep 30
    if rw_wait_linux "Remove Windows: restart after stage 4" 900; then
        rw_observe "$ARTIFACT_DIR/remove-windows-reboot.txt"
        if grep -qx 'loop_devices=0' "$ARTIFACT_DIR/remove-windows-reboot.txt" \
            && ! grep -q 'wootc.host_uuid=' "$ARTIFACT_DIR/remove-windows-reboot.txt"; then
            product_pass windows-removed-boot "Remove Windows: Linux starts again by itself from its own partitions"
        else
            product_fail "Remove Windows: the restart after stage 4 did not start the native Linux"
        fi
    fi
    return 0
}

# rw_observe <file> — what the Linux guest says about itself after stage 4.
rw_observe() {
    local script userdata
    # shellcheck disable=SC2016  # expanded in the guest
    script='echo "cmdline=$(cat /proc/cmdline)"
s=$(findmnt -n -o SOURCE /sysroot 2>/dev/null || findmnt -n -o SOURCE /)
echo "root_source=$s"
d=/dev/$(lsblk -no PKNAME "$s" 2>/dev/null | head -1)
echo "disk=$d"
echo "gpt=$(sfdisk -J "$d" 2>/dev/null | tr -d "\n")"
v=$(findmnt -n -o SOURCE /var 2>/dev/null)
echo "var_source=$v"
echo "var_partuuid=$(blkid -s PARTUUID -o value "$v" 2>/dev/null)"
echo "var_fsuuid=$(blkid -s UUID -o value "$v" 2>/dev/null)"
echo "home_source=$(findmnt -n -o SOURCE -T /var/home 2>/dev/null)"
echo "home_size=$(df -B1 --output=size /var/home 2>/dev/null | tail -1 | tr -d " ")"
echo "loop_devices=$(losetup -n -l 2>/dev/null | wc -l)"
echo "host_mount=$(findmnt -n -o SOURCE /run/initramfs/wootc-host 2>/dev/null)"
efibootmgr -v 2>/dev/null | sed "s/^/efi=/"
esp=$(. /etc/wootc/host-esp.conf 2>/dev/null; echo "$HOST_ESP_UUID")
mkdir -p /run/wootc-e2e-esp && mount -o ro "/dev/disk/by-uuid/$esp" /run/wootc-e2e-esp 2>/dev/null
echo "esp_microsoft=$(test -e /run/wootc-e2e-esp/EFI/Microsoft && echo present || echo absent)"
umount /run/wootc-e2e-esp 2>/dev/null
'
    userdata=$(printf '%q' "$USERDATA_PATH")
    script+="echo \"userdata=\$(cat $userdata 2>/dev/null | head -1)\""
    rw_linux_sh "$script" 300 > "$1" || true
}

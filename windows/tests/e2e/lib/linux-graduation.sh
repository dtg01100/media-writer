# shellcheck shell=bash
# Source-only: "Replace Windows" stage 3 (media-writer#35), the move of Linux
# from root.disk into the partitions that stage 1 set aside.
#
# With Windows booted after the first Phase 2 boot, this:
#   1. arms the move with `wootc.exe graduate` and restarts;
#   2. holds the Phase 2 boot that made the copy to its record
#      (\wootc\install\linux-graduation.json): "graduated", the room's two
#      partitions, a UUID of its own for each copy; this boot's root is still
#      the loop device;
#   3. returns to Windows (the way back still works);
#   4. starts Linux again: the menu now boots the native entry, so root must
#      be the room's root partition, with no loop= and no root.disk attached;
#   5. returns to Windows, where uninstall -remove-partition must refuse to
#      delete the partitions that now hold Linux, and leave both in place;
#   6. and a plain uninstall must refuse too and keep the boot entry and the
#      native kernel, or Linux would no longer start.
# Records linux-graduated, linux-graduated-windows-return, linux-native-boot,
# linux-room-kept and linux-uninstall-kept. Returns non-zero only when Windows could not be
# brought back; every other failure is a recorded product failure.
#
# Callers provide the run's QGA helpers, the result API, ARTIFACT_DIR,
# SCRIPT_DIR, linux_room_observe (run-e2e.sh) and Windows booted and
# identified. Sourcing this file performs no guest or host action.

LINUX_GRADUATION_HOST='/run/initramfs/wootc-host/wootc/install'

# graduation_wait_linux <label> <seconds> — after a restart: Linux, or fail.
graduation_wait_linux() {
    local label="$1" budget="$2" deadline seen=""
    qga_wait_down "$label" 300 || return 1
    deadline=$(deadline_in "$budget")
    while ! past_deadline "$deadline"; do
        if qga_linux_probe; then seen=linux; break; fi
        if qga_windows_probe; then seen=windows; break; fi
        sleep 10
    done
    case "$seen" in
        linux) pass "$label: Linux agent identified" ;;
        windows) product_fail "$label did not happen: Windows answered after the one-time boot"; return 2 ;;
        *) infra_fail "$label: no agent identified itself within $((budget / 60)) minutes"; return 1 ;;
    esac
}

# graduation_back_to_windows <label> <reset-command>
graduation_back_to_windows() {
    WOOTC_QGA_CALL_TIMEOUT=5 qga_call exec /bin/sh -c 'systemctl reboot || systemctl reboot -ff' 2>/dev/null || true
    case "$(p2_reboot_observe)" in
        linux) info "$1: Linux still answering after the reboot request — resetting"; "$2" || true ;;
        *) ;;
    esac
    qga_wait_windows 600
}

# graduation_restart_into_linux <bcd-guid> <storage-root>
graduation_restart_into_linux() {
    local guid="$1" root="$2" disk size
    # Phase 2 writes root.disk through NTFS; keep its ValidDataLength whole.
    disk="${root}\\wootc\\disks\\root.disk"
    # shellcheck disable=SC2016
    size=$(qga_powershell "(Get-Item '$disk').Length" 2>/dev/null | tr -d '\r\n' || true)
    if [[ "$size" =~ ^[0-9]+$ ]] && [ "$size" -gt 0 ]; then
        qga_powershell "fsutil file setvaliddata '$disk' $size" >/dev/null 2>&1 || true
    fi
    if [ -n "$guid" ]; then
        qga_powershell "bcdedit --% /set {fwbootmgr} bootsequence $guid /addfirst" >/dev/null 2>&1 || true
    fi
    if ! qga_powershell "bcdedit --% /enum {fwbootmgr}" 2>/dev/null | tr -d '\r' | grep -qiF "${guid:-bootsequence}"; then
        return 1
    fi
    qga_powershell 'cmd.exe /c "shutdown.exe /a >NUL 2>&1 & shutdown.exe /r /t 1 /f >NUL 2>&1"' >/dev/null 2>&1 || true
}

linux_graduation_check() {
    local guid="$1" root="$2" reset="$3" out rc=0
    local record="$ARTIFACT_DIR/linux-graduation.json" room="$ARTIFACT_DIR/linux-graduation-room.json"
    step "Replace Windows: moving Linux from root.disk into its own partitions (stage 3)..."

    # 1. Arm. The engine writes the GRUB one-time variable and the BCD one-shot.
    out=$(qga_powershell 'cmd.exe /d /c "C:\wootc\wootc.exe graduate 2>&1"' 2>&1 || true)
    printf '%s\n' "$out" | tail -4 | sed 's/^/    graduate: /'
    if ! printf '%s' "$out" | grep -q 'graduation armed'; then
        product_fail "Replace Windows: wootc.exe graduate did not arm the move"
        return 0
    fi
    if ! graduation_restart_into_linux "$guid" "$root"; then
        product_fail "Replace Windows: the move was armed without a one-time boot of the wootc entry"
        return 0
    fi

    # 2. The boot that copies. The copy runs before the root is mounted, so
    #    this boot can take many minutes longer than a plain Phase 2 boot.
    rc=0
    graduation_wait_linux "Graduation boot" 2700 || rc=$?
    [ "$rc" -ne 1 ] || return 1
    [ "$rc" -eq 0 ] || return 0
    qga_call exec /bin/sh -c "cat $LINUX_GRADUATION_HOST/linux-graduation.json" > "$record" 2>/dev/null || true
    qga_call exec /bin/sh -c "cat $LINUX_GRADUATION_HOST/linux-room.json" > "$room" 2>/dev/null || true
    qga_call exec /bin/sh -c "cat $LINUX_GRADUATION_HOST/linux-graduation.log" \
        > "$ARTIFACT_DIR/linux-graduation.log" 2>/dev/null || true
    sed 's/^/    /' "$ARTIFACT_DIR/linux-graduation.log" 2>/dev/null | tail -20
    local graduated=false
    if out=$(python3 "$SCRIPT_DIR/linux-graduation-check.py" graduated "$record" "$room" 2>&1); then
        product_pass linux-graduated "Replace Windows: the copy in the partitions is verified and has UUIDs of its own"
        graduated=true
    else
        printf '%s\n' "$out" | sed 's/^/    linux-graduation: /'
        product_fail "Replace Windows: the move into the partitions did not complete"
    fi
    out=$(qga_call exec /bin/sh -c 'findmnt -n -o SOURCE /sysroot 2>/dev/null || findmnt -n -o SOURCE /' 2>/dev/null | tr -d '\r' || true)
    case "$out" in
        /dev/loop*) pass "Graduation boot: this boot still runs from root.disk ($out)" ;;
        *) product_fail "Graduation boot: the root is '$out', not root.disk" ;;
    esac
    # wootc-esp-sync writes the native entry on this boot; let it finish.
    local deadline state
    deadline=$(deadline_in 300)
    while ! past_deadline "$deadline"; do
        state=$(qga_call exec /bin/sh -c 'systemctl show -p ActiveState --value wootc-esp-sync.service' 2>/dev/null | tr -d '\r\n' || true)
        [ "$state" = activating ] || break
        sleep 5
    done
    qga_call exec /bin/sh -c 'journalctl -b -u wootc-esp-sync --no-pager 2>/dev/null | tail -15' 2>/dev/null \
        | sed 's/^/    esp-sync: /' || true

    # 3. The way back: Windows still starts.
    if ! graduation_back_to_windows "Graduation boot" "$reset"; then
        return 1
    fi
    product_pass linux-graduated-windows-return "Replace Windows: Windows returned after the move"

    # Without a graduated copy there is no native entry and nothing for
    # uninstall to keep: the steps below would only measure that again, and
    # the give-back of step 5 would really run and take the room the final
    # uninstall check needs (run 47516625850).
    if [ "$graduated" != true ]; then
        info "Replace Windows: no graduated copy, so the native boot and the kept-space checks do not run"
        return 0
    fi

    # 4. The native boot: the default entry of the wootc menu.
    if ! graduation_restart_into_linux "$guid" "$root"; then
        infra_fail "Native boot: BCD bootsequence was not set to $guid"
        return 0
    fi
    rc=0
    graduation_wait_linux "Native boot" 900 || rc=$?
    [ "$rc" -ne 1 ] || return 1
    if [ "$rc" -eq 0 ]; then
        # shellcheck disable=SC2016  # expanded in the guest
        qga_call exec /bin/sh -c 'echo "cmdline=$(cat /proc/cmdline)"
s=$(findmnt -n -o SOURCE /sysroot 2>/dev/null || findmnt -n -o SOURCE /)
echo "root_source=$s"
echo "root_partuuid=$(blkid -s PARTUUID -o value "$s" 2>/dev/null)"
echo "root_uuid=$(blkid -s UUID -o value "$s" 2>/dev/null)"
echo "loop_devices=$(losetup -n -l 2>/dev/null | grep -c root.disk)"
echo "host=$(findmnt -n -o SOURCE /run/initramfs/wootc-host 2>/dev/null)"' \
            2>/dev/null | tr -d '\r' > "$ARTIFACT_DIR/linux-native-boot.txt" || true
        sed 's/^/    native: /' "$ARTIFACT_DIR/linux-native-boot.txt"
        if out=$(python3 "$SCRIPT_DIR/linux-graduation-check.py" native "$ARTIFACT_DIR/linux-native-boot.txt" "$record" "$room" 2>&1); then
            product_pass linux-native-boot "Replace Windows: Linux started from its own root partition, with no root.disk"
        else
            printf '%s\n' "$out" | sed 's/^/    linux-native: /'
            product_fail "Replace Windows: the native boot did not start from the root partition"
        fi
        if graduation_record_is_composefs "$record"; then
            graduation_bootc_observe
        fi
        if ! graduation_back_to_windows "Native boot" "$reset"; then
            return 1
        fi
        pass "Native boot: Windows returned"
    fi

    # 5. The give-back must not delete the Linux that now runs from the room.
    step "Replace Windows: uninstall must keep the partitions that hold Linux..."
    # Exit 3 is the one refusal that counts: Linux runs from the space
    # (app/linux_graduation.go exitLinuxInRoom). Any other failure, such as
    # the install folder refused as unsafe (run 47502546559), is not a pass.
    # shellcheck disable=SC2016  # PowerShell variables
    out=$(qga_powershell '& cmd.exe /d /c "C:\wootc\wootc.exe uninstall -remove-partition 2>&1"; Write-Output ("EXIT=" + $LASTEXITCODE)' 2>&1 || true)
    printf '%s\n' "$out" | tail -4 | sed 's/^/    uninstall: /'
    if printf '%s' "$out" | grep -q 'uninstalled'; then
        product_fail "Replace Windows: uninstall gave the space back while Linux runs from it"
        return 0
    fi
    if ! printf '%s' "$out" | tr -d '\r' | grep -qx 'EXIT=3'; then
        product_fail "Replace Windows: uninstall failed, but not with the refusal for a Linux in the space (exit 3)"
        return 0
    fi
    if linux_room_observe "$ARTIFACT_DIR/linux-room-kept.json" \
        && python3 - "$ARTIFACT_DIR/linux-room-kept.json" "$room" <<'PY'
import json, sys
observed = json.load(open(sys.argv[1]))
room = json.load(open(sys.argv[2], encoding='utf-8-sig'))
present = {str(p.get('guid', '')).strip('{}').lower() for p in observed.get('partitions', [])}
wanted = {room['bootPartitionGuid'].lower(), room['rootPartitionGuid'].lower()}
sys.exit(0 if wanted <= present and observed.get('receipt') else 3)
PY
    then
        product_pass linux-room-kept "Replace Windows: uninstall refused to delete the partitions that hold Linux, and both remain"
    else
        product_fail "Replace Windows: after the refused uninstall the partitions or their receipt are not all there"
    fi

    # 6. Any uninstall that does not give the space back (a plain uninstall, or
    #    -remove-linux without -remove-partition) would delete the boot entry
    #    and EFI\wootc while leaving the partitions full. Both must refuse with
    #    exit 3 and leave the boot entry and native kernel in place.
    step "Replace Windows: an uninstall without -remove-partition must not stop Linux from starting..."
    for un_cmd in 'C:\wootc\wootc.exe uninstall' 'C:\wootc\wootc.exe uninstall -remove-linux'; do
        # shellcheck disable=SC2016  # PowerShell variables
        out=$(WOOTC_QGA_CALL_TIMEOUT=900 qga_powershell '& cmd.exe /d /c "'"$un_cmd"' 2>&1"; Write-Output "EXIT=$LASTEXITCODE"' 2>&1 || true)
        printf '%s\n' "$out" | tail -4 | sed 's/^/    uninstall: /'
        if ! printf '%s' "$out" | tr -d '\r' | grep -qx 'EXIT=3'; then
            product_fail "Replace Windows: '$un_cmd' did not refuse while Linux runs from the space (exit 3)"
            return 0
        fi
    done
    # shellcheck disable=SC2016  # PowerShell variables
    out=$(qga_powershell '$fw = (& bcdedit.exe /enum firmware | Out-String)
$guid = "'"$guid"'"
$sysDisk = (Get-Partition -DriveLetter C).DiskNumber
$p = Get-Partition -DiskNumber $sysDisk | Where-Object { $_.GptType -eq "{c12a7328-f81f-11d2-ba4b-00a0c93ec93b}" } | Select-Object -First 1
$path = ($p.AccessPaths | Where-Object { $_ -like "\\?\Volume*" } | Select-Object -First 1)
$entry = [bool]($guid -and ($fw -match [regex]::Escape($guid)))
# A composefs system boots natively with the deployer kernel and the overlay
# (payload/migration/wootc-cfs-boot), not with a native-vmlinuz.
$native = [bool]($path -and ([IO.File]::Exists("${path}EFI\wootc\native-vmlinuz") -or ([IO.File]::Exists("${path}EFI\wootc\deployer-vmlinuz") -and [IO.File]::Exists("${path}EFI\wootc\phase2-overlay.cpio"))))
Write-Output "ENTRY=$entry"
Write-Output "NATIVE=$native"' 2>&1 | tr -d '\r' || true)
    printf '%s\n' "$out" | grep -E '^(ENTRY|NATIVE)=' | sed 's/^/    boot: /'
    if printf '%s' "$out" | grep -qx 'ENTRY=True' && printf '%s' "$out" | grep -qx 'NATIVE=True'; then
        product_pass linux-uninstall-kept "Replace Windows: a plain uninstall refused, and the boot entry and the native kernel remain"
    else
        product_fail "Replace Windows: after the refused plain uninstall the boot entry or the native kernel is gone"
    fi
}

# graduation_record_is_composefs <record.json> — the move was root only
# (an empty /boot pair): a bootc composefs system such as Bluefin Dakota.
graduation_record_is_composefs() {
    python3 - "$1" <<'PY' 2>/dev/null
import json, sys
r = json.load(open(sys.argv[1], encoding='utf-8-sig'))
sys.exit(0 if r.get('state') == 'graduated' and not r.get('sourceBootUuid') and not r.get('nativeBootUuid') else 1)
PY
}

# graduation_bootc_observe — bootc on the moved composefs system (#232). On a
# root.disk boot, `bootc status` failed with "ESP with uuid ... not found"
# (#225): GRUB names the Windows ESP, and bootc looks only on the disk of its
# root. After the move, root is on that disk. This records what bootc says
# and whether `bootc upgrade` runs; it is evidence, not a gate.
graduation_bootc_observe() {
    local out
    step "Replace Windows: bootc status and bootc upgrade on the moved system..."
    # shellcheck disable=SC2016  # expanded in the guest
    out=$(WOOTC_QGA_CALL_TIMEOUT=1000 qga_call exec /bin/sh -c 'bootc status --format=json > /run/wootc-e2e-bootc-status.json 2> /run/wootc-e2e-bootc-status.err
echo "status_exit=$?"
sed -n 1,5p /run/wootc-e2e-bootc-status.err | sed "s/^/status_err=/"
python3 -c "import json,sys; d=json.load(open(sys.argv[1])); s=d.get(\"status\",{}); b=(s.get(\"booted\") or {}); print(\"booted_image=\" + str(((b.get(\"image\") or {}).get(\"image\") or {}).get(\"image\",\"\"))); print(\"staged=\" + str(bool(s.get(\"staged\"))))" /run/wootc-e2e-bootc-status.json 2>/dev/null
timeout 900 bootc upgrade > /run/wootc-e2e-bootc-upgrade.log 2>&1
echo "upgrade_exit=$?"
tail -n 8 /run/wootc-e2e-bootc-upgrade.log | sed "s/^/upgrade_log=/"
bootc status --format=json 2>/dev/null | python3 -c "import json,sys; print(\"staged_after=\" + str(bool(json.load(sys.stdin).get(\"status\",{}).get(\"staged\"))))" 2>/dev/null
ls /sysroot/boot/loader/entries 2>/dev/null | sed "s/^/entry=/"' 2>/dev/null | tr -d '\r' || true)
    printf '%s\n' "$out" > "$ARTIFACT_DIR/linux-native-bootc.txt"
    printf '%s\n' "$out" | sed 's/^/    bootc: /'
    if printf '%s\n' "$out" | grep -qx 'status_exit=0'; then
        info "Replace Windows: bootc status works on the moved composefs system"
    else
        info "Replace Windows: bootc status FAILED on the moved composefs system (see linux-native-bootc.txt)"
    fi
    if printf '%s\n' "$out" | grep -qx 'upgrade_exit=0'; then
        info "Replace Windows: bootc upgrade exited 0 on the moved composefs system"
    else
        info "Replace Windows: bootc upgrade FAILED on the moved composefs system (see linux-native-bootc.txt)"
    fi
}

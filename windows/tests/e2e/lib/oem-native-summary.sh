# shellcheck shell=bash
# The OEM (scripted) cell's first-boot summary, observed in the app the
# product ships.
#
# The Wails control panel was removed (#817). wootc.exe is now the headless
# install engine: started with no arguments it prints a usage line and exits 2
# (app/main.go), so it never renders and never writes e2e-ready.json. Nightly
# run 47471098616 failed on exactly that: "wootc.exe did not render within
# 90 s — e2e-ready.json never appeared", with no wootc.exe window on screen.
#
# The product's GUI is the native WinUI shell (Wootc.Shell.exe). On the OEM
# path the production setup package installs it (setup-wootc.ps1 -SetupExe;
# shell/packaging/setup.iss puts it at {autopf}\wootc Native\<brand>\bundle).
# The summary is checked through that installed shell, with the same observer
# (native-proof-observer.ps1) and validator (native-proof.py summary) as the
# native GUI cell's native_summary_capture.
#
# Needs SCRIPT_DIR, NATIVE_PACKAGE_DIR, NATIVE_SETUP_ASSET, NATIVE_SETUP_BRAND,
# FIRSTBOOT_RECORD_FILE, fail, infra_fail, qga_windows_probe,
# qga_restart_windows, qga_wait_windows, gui_prepare_account (gui-session.sh),
# native_summary_capture (native-proof.sh) and gui-native.sh.

# Before any VM work: the staged setup must carry this run's native package,
# whose Wootc.Shell.exe digest and build identity the validator checks.
# Sets NATIVE_BRAND, NATIVE_BUILD and NATIVE_BUNDLE_PARENT.
oem_native_package_identity() {
    local identity
    identity=$(python3 "$SCRIPT_DIR/native-package.py" check "$NATIVE_PACKAGE_DIR") || {
        fail "OEM control-panel proof: no valid native shell package in $NATIVE_PACKAGE_DIR for the staged setup ${NATIVE_SETUP_ASSET:-<none>}"
        return 1
    }
    NATIVE_BRAND=$(printf '%s' "$identity" | sed -n 's/.* brandId=\([a-z]*\) .*/\1/p')
    NATIVE_BUILD=$(printf '%s' "$identity" | sed -n 's/^buildId=\([0-9a-f]*\) .*/\1/p')
    if [ -z "$NATIVE_BRAND" ] || [ -z "$NATIVE_BUILD" ]; then
        fail "OEM control-panel proof: native package identity is unreadable: $identity"
        return 1
    fi
    if [ "$NATIVE_BRAND" != "${NATIVE_SETUP_BRAND:-}" ]; then
        fail "OEM control-panel proof: native package brand $NATIVE_BRAND differs from the setup brand ${NATIVE_SETUP_BRAND:-<none>}"
        return 1
    fi
    # shellcheck disable=SC2034 # Read by gui_native_bundle_ps (gui-native.sh).
    NATIVE_BUNDLE_PARENT="wootc Native"
}

# After the Phase-2 return to Windows: the installed Wootc.Shell.exe must
# render this boot's kernel, source image, bridge counts and boot ID.
verify_oem_native_summary() {
    qga_windows_probe || { fail "Control-panel proof requires positive Windows identity"; return 1; }
    if [ -z "${NATIVE_SETUP_ASSET:-}" ] || [ "${NATIVE_BUNDLE_PARENT:-}" != "wootc Native" ]; then
        fail "Control-panel proof: this OEM run installed no native setup package (WOOTC_E2E_SETUP_EXE), so it has no control panel to observe; wootc.exe is the headless engine since #817"
        return 1
    fi
    # Expected facts come from the live Linux observer, never from a UI model.
    jq -e '.current | (.kernel|type)=="string" and (.kernel|length)>0 and
        (.bootId|type)=="string" and (.bootId|length)>0 and
        ((.image.sourceRef // .image.ref)|type)=="string" and ((.image.sourceRef // .image.ref)|length)>0 and
        (.bridge.boundFolders|type)=="number" and (.bridge.matchedUsers|type)=="number"' \
        "$FIRSTBOOT_RECORD_FILE" > /dev/null 2>&1 || { fail "Independent first-boot UI facts unavailable"; return 1; }
    # Every exit below names its cause: a bare `return 1` here once ended a
    # run with no [FAIL] line at all (E2E 39961283836, failureCount 0).
    gui_prepare_account || { fail "Control-panel proof: the Windows UI fixture account could not be prepared"; return 1; }
    if [ "$GUI_ACCOUNT_RESTART" = true ]; then
        # One observed restart: boot baseline, a single request, then a new
        # boot (qga_restart_windows). A bare shutdown plus qga_wait_reboot
        # has no baseline and is refused (E2E 39931657846).
        qga_restart_windows "Windows UI fixture account repair" 600 || { fail "Control-panel proof: the account-repair restart was not observed"; return 1; }
        qga_wait_windows 120 || { fail "Control-panel proof: Windows did not answer after the account-repair restart"; return 1; }
    fi
    local summary_rc=0
    native_summary_capture || summary_rc=$?
    if [ "$summary_rc" -eq "${WOOTC_QGA_TRANSPORT_EXIT:-42}" ]; then
        infra_fail "Control-panel proof: QGA channel lost before the installed native shell could be observed"
        return 1
    elif [ "$summary_rc" -ne 0 ]; then
        fail "Control-panel proof: the installed native shell did not render this boot's observed facts"
        return 1
    fi
    pass "Installed native shell renders this boot's kernel, source image, bridge counts and boot ID"
}

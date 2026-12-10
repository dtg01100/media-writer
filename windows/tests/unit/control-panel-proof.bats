#!/usr/bin/env bats
setup() { ROOT="$(cd "$BATS_TEST_DIRNAME/../.." && pwd)"; }
@test "Windows UI receipts reject missing, stale and falsely passed rendered fields" {
    run python3 -m unittest discover -s "$ROOT/tests/unit" -p test_control_panel_receipt.py -v
    [ "$status" -eq 0 ]
}

# The OEM summary gate with every guest operation stubbed. A stub that the
# gate must not reach leaves a marker file.
load_oem_gate() {
    # shellcheck source=tests/e2e/lib/gui-native.sh
    source "$ROOT/tests/e2e/lib/gui-native.sh"
    # shellcheck source=tests/e2e/lib/oem-native-summary.sh
    source "$ROOT/tests/e2e/lib/oem-native-summary.sh"
    SCRIPT_DIR="$ROOT/tests/e2e"
    FIRSTBOOT_RECORD_FILE="$BATS_TEST_TMPDIR/observed.json"
    NATIVE_SETUP_ASSET=wootc-Installer-Setup.exe
    NATIVE_SETUP_BRAND=wootc
    NATIVE_BRAND=wootc
    NATIVE_BUNDLE_PARENT="wootc Native"
    GUI_ACCOUNT_RESTART=false
    fail() { printf '[FAIL] %s\n' "$*" >&2; }
    infra_fail() { printf '[INFRA] %s\n' "$*" >&2; }
    pass() { printf '[PASS] %s\n' "$*"; }
    qga_windows_probe() { return 0; }
    gui_prepare_account() { touch "$BATS_TEST_TMPDIR/fixture-mutated"; }
    qga_restart_windows() { printf '%s\n' "$1" > "$BATS_TEST_TMPDIR/restart"; }
    qga_wait_windows() { return 0; }
    native_summary_capture() { touch "$BATS_TEST_TMPDIR/summary-observed"; return "${SUMMARY_RC:-0}"; }
    printf '{"current":{"kernel":"6.12","bootId":"b","image":{"sourceRef":"ghcr.io/x/y:z"},"bridge":{"boundFolders":1,"matchedUsers":1}}}' \
        > "$FIRSTBOOT_RECORD_FILE"
}

# Nightly 47471098616: the OEM cell launched C:\wootc\wootc.exe with no
# arguments and waited 90 s for e2e-ready.json. wootc.exe is the headless
# engine since #817 (Wails removed); with no arguments it exits 2.
@test "wootc.exe has no GUI, so the OEM summary does not launch it" {
    grep -q 'os.Exit(2)' "$ROOT/app/main.go"
    run grep -n 'wailsapp' "$ROOT/app/main.go"
    [ "$status" -ne 0 ]
    [ ! -e "$ROOT/tests/e2e/launch-control-panel-proof.ps1" ]
    local runner="$ROOT/tests/e2e/run-e2e.sh" summary
    summary=$(sed -n '/Verifying the real Windows control-panel first-boot summary/,/^    fi$/p' "$runner")
    [[ "$summary" == *'native_summary_capture'* ]]
    [[ "$summary" == *'verify_oem_native_summary ||'* ]]
    [[ "$summary" != *'verify_installed_boot_gui'* ]]
    run grep -nE '^[^#]*(e2e-ready\.json|wootc\\wootc\.exe)' "$ROOT/tests/e2e/lib/oem-native-summary.sh"
    [ "$status" -ne 0 ]
}

@test "the OEM summary refuses guest changes before positive Windows identity" {
    load_oem_gate
    qga_windows_probe() { return 1; }
    run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"positive Windows identity"* ]]
    [ ! -e "$BATS_TEST_TMPDIR/fixture-mutated" ]
    [ ! -e "$BATS_TEST_TMPDIR/summary-observed" ]
}

@test "an OEM run without the native setup package is a named failure, not a pass" {
    load_oem_gate
    NATIVE_SETUP_ASSET=""
    run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"installed no native setup package"* ]]
    [ ! -e "$BATS_TEST_TMPDIR/summary-observed" ]
    load_oem_gate
    NATIVE_BUNDLE_PARENT=""
    run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"installed no native setup package"* ]]
    [ ! -e "$BATS_TEST_TMPDIR/summary-observed" ]
}

@test "the OEM summary refuses fixture changes when independent Linux facts are absent" {
    load_oem_gate
    printf '{"current":{"kernel":"6.12"}}' > "$FIRSTBOOT_RECORD_FILE"
    run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"Independent first-boot UI facts unavailable"* ]]
    [ ! -e "$BATS_TEST_TMPDIR/fixture-mutated" ]
    [ ! -e "$BATS_TEST_TMPDIR/summary-observed" ]
}

@test "the OEM summary is observed in the installed native shell after the account is prepared" {
    load_oem_gate
    run verify_oem_native_summary
    [ "$status" -eq 0 ]
    [ -e "$BATS_TEST_TMPDIR/fixture-mutated" ]
    [ -e "$BATS_TEST_TMPDIR/summary-observed" ]
    [ ! -e "$BATS_TEST_TMPDIR/restart" ]
    [[ "$output" == *"[PASS] Installed native shell renders"* ]]
}

@test "a native shell that does not render the observed facts is a named failure" {
    load_oem_gate
    SUMMARY_RC=1 run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"[FAIL] Control-panel proof: the installed native shell did not render"* ]]
    [[ "$output" != *"[PASS]"* ]]
}

@test "a lost QGA channel during the OEM summary does not blame the native shell" {
    load_oem_gate
    SUMMARY_RC=42 run verify_oem_native_summary
    [ "$status" -ne 0 ]
    [[ "$output" == *"[INFRA]"* ]]
    [[ "$output" != *"[FAIL]"* ]]
    [[ "$output" != *"[PASS]"* ]]
}

@test "the OEM summary restarts Windows only through the observed-restart helper" {
    # E2E 39931657846: the account-repair restart called qga_wait_reboot with
    # no pre-request boot observation, which the transport refuses.
    load_oem_gate
    gui_prepare_account() { GUI_ACCOUNT_RESTART=true; }
    run verify_oem_native_summary
    [ "$status" -eq 0 ]
    [ "$(cat "$BATS_TEST_TMPDIR/restart")" = "Windows UI fixture account repair" ]
    local runner="$ROOT/tests/e2e/run-e2e.sh"
    run grep -nE '^[^#]*\bqga_wait_reboot\b' "$runner" "$ROOT/tests/e2e/lib/oem-native-summary.sh"
    [ "$status" -ne 0 ]
}

@test "the OEM summary gate has no unnamed exit" {
    local body
    body=$(sed -n '/^verify_oem_native_summary() {/,/^}/p' "$ROOT/tests/e2e/lib/oem-native-summary.sh")
    [ -n "$body" ]
    printf '%s\n' "$body" | awk '/return 1/ && !/fail / && prev !~ /fail / { print "unnamed exit: " $0; bad=1 } { prev=$0 } END { exit bad }'
}

# A stand-in package: native-package.py check prints this identity.
fake_package_identity() {
    load_oem_gate
    unset NATIVE_BRAND NATIVE_BUILD NATIVE_BUNDLE_PARENT
    NATIVE_PACKAGE_DIR="$BATS_TEST_TMPDIR/pkg"
    python3() { [ "$2" = check ] && printf '%s\n' "$IDENTITY"; [ -n "$IDENTITY" ]; }
}

@test "the OEM package identity binds the shell to the staged setup's brand and install path" {
    IDENTITY="buildId=0123456789abcdef0123456789abcdef01234567 brandId=wootc files=9"
    fake_package_identity
    oem_native_package_identity
    [ "$NATIVE_BRAND" = wootc ]
    [ "$NATIVE_BUILD" = 0123456789abcdef0123456789abcdef01234567 ]
    [ "$NATIVE_BUNDLE_PARENT" = "wootc Native" ]
    # setup.iss: DefaultDirName={autopf}\wootc Native\{#BrandId}, files in {app}\bundle.
    grep -q 'DefaultDirName={autopf}\\wootc Native\\{#BrandId}' "$ROOT/shell/packaging/setup.iss"
    [[ "$(gui_native_bundle_ps)" == *'"wootc Native\wootc\bundle"'* ]]
}

@test "the OEM package identity refuses a missing package or another brand" {
    IDENTITY=""
    fake_package_identity
    run oem_native_package_identity
    [ "$status" -ne 0 ]
    [[ "$output" == *"no valid native shell package"* ]]
    IDENTITY="buildId=0123456789abcdef0123456789abcdef01234567 brandId=bazzite files=9"
    fake_package_identity
    run oem_native_package_identity
    [ "$status" -ne 0 ]
    [[ "$output" == *"differs from the setup brand wootc"* ]]
}

@test "the GUI cell keeps the preview path and an unknown bundle parent is refused" {
    NATIVE_BRAND=wootc
    # shellcheck source=tests/e2e/lib/gui-native.sh
    source "$ROOT/tests/e2e/lib/gui-native.sh"
    unset NATIVE_BUNDLE_PARENT
    [[ "$(gui_native_bundle_ps)" == *'"wootc Native Preview\wootc\bundle"'* ]]
    NATIVE_BUNDLE_PARENT='x"; Remove-Item C:\ -Recurse; "'
    run gui_native_bundle_ps
    [ "$status" -ne 0 ]
}

@test "OEM Phase-2 cells build and stage the native package the summary needs" {
    local wf="$ROOT/../.github/workflows/windows-e2e-hosted.yml" job env
    job=$(sed -n '/^  native-shell:$/,/^    runs-on:/p' "$wf" | sed -n 's/^    if: //p')
    env=$(sed -n 's/^      NATIVE: //p' "$wf")
    [ -n "$job" ]
    # The e2e job waits for the native-shell job, so both conditions must agree.
    [ "$job" = "$env" ]
    [[ "$job" == *"inputs.gui_frontend == 'native'"* ]]
    # Not gated on gui_install alone: the nightly OEM cell (gui_install=false).
    [[ "$job" == *"inputs.gui_install || (!inputs.phase3 && inputs.fault_inject == '')"* ]]
    # The staged setup reaches setup-wootc.ps1 through WOOTC_E2E_SETUP_EXE.
    grep -q 'echo "WOOTC_E2E_SETUP_EXE=$setup_name" >> "$GITHUB_ENV"' "$wf"
    grep -q '\$setupArgs.SetupExe = ' "$ROOT/tests/e2e/oem/run-wootc-e2e.ps1"
}

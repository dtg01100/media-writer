#!/usr/bin/env bats
# boot-assets-workflow.bats — the boot artifacts of a media-writer release (#40).
#
# The Windows app downloads its deployer, shim and GRUB from the release it
# was built for (app/deployer_url.go). windows-release.yml builds them for
# its own v* releases; windows-boot-assets.yml builds them for the
# media-writer-vX.Y.Z releases of release.yml. The two builds must ship the
# same shim: a single-signed shim fails at "bad shim signature" (#322).

RELEASE=../.github/workflows/windows-release.yml
BOOT=../.github/workflows/windows-boot-assets.yml
MW_RELEASE=../.github/workflows/release.yml
WINUI=../.github/workflows/windows-winui-preview.yml

shim_pin() {
    grep -o 'SHIM_NVR="[^"]*"' "$1"
}

shim_hash() {
    grep -o 'SHIM_SHA256="[0-9a-f]\{64\}"' "$1"
}

@test "both release paths pin the same dual-signed shim" {
    [ -n "$(shim_pin "$RELEASE")" ]
    [ "$(shim_pin "$RELEASE")" = "$(shim_pin "$BOOT")" ]
    [ -n "$(shim_hash "$RELEASE")" ]
    [ "$(shim_hash "$RELEASE")" = "$(shim_hash "$BOOT")" ]
    for wf in "$RELEASE" "$BOOT"; do
        grep -q 'echo "$SHIM_SHA256  $RUNNER_TEMP/$SHIM_NVR.rpm" | sha256sum -c -' "$wf"
        if grep -q "dnf install -y -q '\$SHIM_RPM'" "$wf"; then false; fi
    done
    grep -q 'shim-authorities.py --require 2023' "$BOOT"
}

@test "the boot assets carry every file the app downloads, MokManager included" {
    for name in deployer-vmlinuz deployer-initramfs.img shimx64.efi grubx64.efi mmx64.efi wubildr.efi; do
        grep -q "\"$name\"" app/deployer_windows.go
        grep -q "$name" "$BOOT"
    done
}

@test "the private seed signs boot-SHA256SUMS and never leaves the job" {
    grep -q "trap 'rm -f \"\$key_dir/seed\"' EXIT" "$BOOT"
    grep -q 'signmanifest sign "$key_dir/seed" ../release-assets/boot-SHA256SUMS' "$BOOT"
    grep -q 'cp "$key_dir/public.hex" release-assets/artifact-public-key.hex' "$BOOT"
    ! grep -q 'seed' <(sed -n '/upload-artifact/,$p' "$BOOT")
}

@test "a media-writer release stamps its MSI engine and attaches the boot assets" {
    grep -q 'uses: \$/.github/workflows/windows-boot-assets.yml' "$MW_RELEASE"
    grep -q "release_tag: \${{ needs.version.outputs.dry_run == 'false' && needs.version.outputs.tag || '' }}" "$MW_RELEASE"
    grep -q 'boot_assets_artifact:' "$MW_RELEASE"
    grep -q 'sha256sum -c --ignore-missing boot-SHA256SUMS' "$MW_RELEASE"
    grep -q 'boot_assets_artifact:' "$WINUI"
    grep -q 'name: ${{ inputs.boot_assets_artifact }}' "$WINUI"
}

@test "the app reads the boot manifest of a media-writer release" {
    grep -q 'releasesBaseURL = "https://github.com/tuna-os/media-writer/releases/"' app/deployer_url.go
    grep -q 'bootManifestName = "boot-SHA256SUMS"' app/deployer_url.go
}

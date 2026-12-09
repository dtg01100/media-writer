#!/usr/bin/env bash
# install-config.json -> fisherman recipe.json adapter.
#
# This file is sourced by bootsahi-agent.sh. RECIPE_FILE is intentionally an
# injected output path so the adapter has no first-boot lifecycle concerns.

# build_recipe cfg root esp deploy_ref [platform]
#
# platform is "apple-silicon" (the default) or "intel-mac". It selects the
# boot chain the installed system needs:
#   - apple-silicon: m1n1 -> U-Boot -> EFI needs systemd-boot, and bootc
#     honours that choice only on its composefs deployment path.
#   - intel-mac: the Mac firmware (or OpenCore in the VM E2E) starts the EFI
#     loader on TUNAESP. tunaOS x86_64 images ship bootupd and GRUB, so the
#     install takes bootc's ostree path with GRUB, as the Windows deployer does
#     for the same images.
build_recipe() {
    local cfg="$1" root="$2" esp="$3" deploy_ref="$4" platform="${5:-apple-silicon}"
    local bootloader composefs
    : "${RECIPE_FILE:?RECIPE_FILE must name the recipe output}"

    case "$platform" in
        intel-mac) bootloader="grub2" composefs=false ;;
        *) bootloader="systemd" composefs=true ;;
    esac

    jq -n \
        --argjson c "$(cat "$cfg")" \
        --arg root "$root" \
        --arg esp "$esp" \
        --arg deploy "$deploy_ref" \
        --arg bootloader "$bootloader" \
        --argjson composefs "$composefs" \
        '
        {
            customMounts: [
                # Never format the existing ESP: on Apple silicon it already
                # holds the Apple firmware and boot chain, and on an Intel Mac
                # it holds the bootstrap that is running now. Fisherman still
                # mounts an "unformatted" custom mount and records it as the ESP.
                { partition: $esp, target: "/boot/efi", fstype: "unformatted" },
                { partition: $root, target: "/", fstype: $c.filesystem }
            ],
            # Deploy exactly the digest cosign verified, while retaining the
            # mutable targetImgref as the installed-system update source.
            image: $deploy,
            targetImgref: $c.targetImgref,
            imageType: "bootc",
            bootloader: $bootloader,
            composeFsBackend: $composefs,
            hostname: $c.hostname,
            encryption: ($c.encryption // {type: "none"}),
            user: ($c.user // {}),
            flatpaks: [],
            distroID: "bootsahi"
        }
        ' >"$RECIPE_FILE"
}

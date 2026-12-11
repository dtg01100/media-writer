#!/bin/bash
# "Lived-in Bluefin" fixture (D3-D12 of tuna-os/media-writer#167, ported
# from tuna-os/media-writer#173). Runs as root on the guest:
#
#   ssh root@guest bash -s -- layer  < tests/lived-in.sh   # then reboot
#   ssh root@guest bash -s -- seed   < tests/lived-in.sh
#   ssh root@guest bash -s -- assert < tests/lived-in.sh   # after migration
#
# `layer` makes an rpm-ostree change, which needs a reboot to boot. `seed`
# makes the state a Bluefin user has after some months and writes what it
# expects to $EXPECT. The harness copies that file to the host before the
# migration and back to the guest (in /run) for `assert`, so the migration
# cannot change the expectations. Each check prints "OK:" or "FAIL:".
set -euo pipefail

MODE="${1:?usage: lived-in.sh layer|seed|assert}"
EXPECT_DIR=/var/lib/e2e-lived-in
EXPECT="$EXPECT_DIR/expect"
# A small package that Bluefin does not ship (checked in `layer`).
LAYERED_PACKAGE="${LAYERED_PACKAGE:-sl}"
ADMIN=e2eadmin
ADMIN_UID=1500
ADMIN_PASSWORD='e2e-Lived-in-1'
CONTAINER_IMAGE=docker.io/library/alpine:3.22
# Groups that Bluefin DX adds its users to; the ones the image has are seeded.
DX_GROUPS="docker libvirt incus-admin"

fail() { echo "FAIL: $*"; exit 1; }
ok() { echo "OK: $*"; }
retry() {
    local n
    for n in 1 2 3; do
        "$@" && return 0
        echo "retry $n/3: $*" >&2
        sleep $((n * 10))
    done
    return 1
}
as_admin() {
    local uid
    uid=$(id -u "$ADMIN")
    # Dakota has no runuser; both images have sudo.
    local switch=(runuser -u "$ADMIN" --)
    command -v runuser >/dev/null || switch=(sudo -u "$ADMIN" --)
    (cd "/var/home/$ADMIN" && "${switch[@]}" env HOME="/var/home/$ADMIN" \
        XDG_RUNTIME_DIR="/run/user/$uid" \
        DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" "$@")
}
expect() { printf '%s=%s\n' "$1" "$2" >> "$EXPECT"; }
expected() { sed -n "s/^$1=//p" "${EXPECT_FILE:-/run/e2e-lived-in.expect}" | head -n 1; }

layer() {
    if rpm -q "$LAYERED_PACKAGE" >/dev/null 2>&1; then
        fail "the base image already ships $LAYERED_PACKAGE; pick another package"
    fi
    retry rpm-ostree install --idempotent --assumeyes "$LAYERED_PACKAGE" \
        || fail "rpm-ostree install $LAYERED_PACKAGE"
    ok "layered $LAYERED_PACKAGE; it boots after the reboot"
}

wait_for_user_bus() {
    local uid="$1" n
    for n in $(seq 1 60); do
        [ -S "/run/user/$uid/bus" ] && return 0
        sleep 1
    done
    fail "the user manager of uid $uid has no session bus"
}

seed() {
    rm -rf "$EXPECT_DIR"
    mkdir -p "$EXPECT_DIR"
    : > "$EXPECT"

    # D4: the layered package boots; the migration must not carry it over.
    rpm -q "$LAYERED_PACKAGE" >/dev/null || fail "$LAYERED_PACKAGE is not in the booted deployment"
    expect layered_package "$LAYERED_PACKAGE"

    # D8: hostname, time zone, locale and keyboard map, as GNOME Settings
    # and the ISO write them.
    hostnamectl set-hostname e2e-lived-in
    timedatectl set-timezone America/Denver
    localectl set-locale LANG=de_DE.UTF-8
    localectl set-keymap de
    expect hostname e2e-lived-in
    expect timezone America/Denver

    # D5: the first user is an administrator with UID 1000, as GNOME Initial
    # Setup makes it (the harness fixture then uses this account), and a
    # second administrator has another UID and a password.
    getent passwd realuser >/dev/null || useradd -m -U -u 1000 -G wheel realuser
    useradd -m -u "$ADMIN_UID" -U -G wheel -c "E2E admin" "$ADMIN"
    printf '%s:%s\n' "$ADMIN" "$ADMIN_PASSWORD" | chpasswd
    expect admin_uid "$ADMIN_UID"
    expect admin_hash "$(getent shadow "$ADMIN" | cut -d: -f2)"
    # A5: the DX groups that this image has, with the admin in each.
    local group
    for group in $DX_GROUPS; do
        if getent group "$group" >/dev/null; then
            usermod -aG "$group" "$ADMIN"
            expect "group_$group" "$(getent group "$group" | cut -d: -f3)"
        fi
    done

    # A user manager for the admin, as a login gives it: rootless podman and
    # dconf need its runtime directory and session bus.
    loginctl enable-linger "$ADMIN"
    systemctl start "user@$ADMIN_UID.service"
    wait_for_user_bus "$ADMIN_UID"

    # D6: a rootless podman container and a distrobox in the admin's home.
    retry as_admin podman pull --quiet "$CONTAINER_IMAGE" >/dev/null || fail "podman pull"
    as_admin podman create --name e2e-box "$CONTAINER_IMAGE" true >/dev/null
    expect container e2e-box
    if command -v distrobox >/dev/null; then
        as_admin distrobox create --yes --no-entry --image "$CONTAINER_IMAGE" --name e2e-dbox >/dev/null
        expect distrobox e2e-dbox
    fi

    # D10: GNOME settings in the dconf database and a user extension.
    local ext="/var/home/$ADMIN/.local/share/gnome-shell/extensions/e2e-lived-in@projectbluefin"
    as_admin mkdir -p "$ext"
    as_admin tee "$ext/metadata.json" >/dev/null <<'EXT'
{"name": "E2E lived-in", "uuid": "e2e-lived-in@projectbluefin", "shell-version": ["47", "48", "49", "50"]}
EXT
    as_admin gsettings set org.gnome.desktop.interface color-scheme prefer-dark
    as_admin gsettings set org.gnome.shell enabled-extensions "['e2e-lived-in@projectbluefin']"
    [ -s "/var/home/$ADMIN/.config/dconf/user" ] || fail "gsettings wrote no dconf database"
    expect color_scheme "'prefer-dark'"

    # D7: a Wi-Fi and a VPN profile. WireGuard needs no NetworkManager plugin.
    local nm=/etc/NetworkManager/system-connections
    mkdir -p "$nm"
    cat > "$nm/e2e-wifi.nmconnection" <<'WIFI'
[connection]
id=e2e-wifi
uuid=6f0c5a4e-2b1d-4c43-9d1e-0e2e00000001
type=wifi
autoconnect=false

[wifi]
mode=infrastructure
ssid=e2e-lived-in

[wifi-security]
key-mgmt=wpa-psk
psk=e2e-wifi-secret

[ipv4]
method=auto

[ipv6]
method=auto
WIFI
    cat > "$nm/e2e-vpn.nmconnection" <<'VPN'
[connection]
id=e2e-vpn
uuid=6f0c5a4e-2b1d-4c43-9d1e-0e2e00000002
type=wireguard
autoconnect=false
interface-name=e2ewg0

[wireguard]
private-key=yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=

[wireguard-peer.xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg=]
endpoint=192.0.2.1:51820
allowed-ips=0.0.0.0/0;

[ipv4]
address1=10.99.0.2/24
method=manual

[ipv6]
method=disabled
VPN
    chmod 600 "$nm/e2e-wifi.nmconnection" "$nm/e2e-vpn.nmconnection"
    nmcli connection reload
    grep -qx e2e-vpn <<<"$(nmcli -t -f NAME connection show)" || fail "NetworkManager did not load e2e-vpn"
    expect nm_profiles "e2e-wifi e2e-vpn"

    # D9: local /etc edits. hosts and sudoers.d are in the harness fixture.
    echo "server 192.0.2.123 iburst # e2e-lived-in" >> /etc/chrony.conf
    expect chrony_line "server 192.0.2.123 iburst # e2e-lived-in"

    # D11: a CUPS printer. cupsd writes printers.conf a short time after the
    # change, so wait for the file.
    lpadmin -p e2e-printer -E -v socket://192.0.2.10:9100 -D "E2E printer" 2>&1 \
        | grep -v 'deprecated' || true
    local n
    for n in $(seq 1 60); do
        grep -q '<Printer e2e-printer>' /etc/cups/printers.conf 2>/dev/null && break
        sleep 2
    done
    grep -q '<Printer e2e-printer>' /etc/cups/printers.conf || fail "CUPS did not write e2e-printer"
    expect printer e2e-printer

    # D12: the SSH host keys.
    expect ssh_host_keys "$(cat /etc/ssh/ssh_host_*_key.pub | sha256sum | cut -d' ' -f1)"

    # D3: Homebrew as Bluefin's first boot unpacks it, when the image ships it.
    local brew=/var/home/linuxbrew/.linuxbrew/bin/brew
    if [ -e /usr/share/homebrew.tar.zst ]; then
        for n in $(seq 1 90); do
            [ -x "$brew" ] && break
            sleep 2
        done
        [ -x "$brew" ] || fail "Homebrew was not unpacked to /var/home/linuxbrew"
        expect brew "$(sha256sum "$brew" | cut -d' ' -f1)"
    fi
    ok "seeded the lived-in fixture"
    cat "$EXPECT"
}

assert_lived_in() {
    [ -s "${EXPECT_FILE:-/run/e2e-lived-in.expect}" ] || fail "no expectations file"
    # Check every item and fail at the end, so that one run shows each loss.
    set +e
    local failures=0
    fail() { echo "FAIL: $*"; failures=$((failures + 1)); }
    local v

    # D4: the layered package is gone; the target image does not have it.
    v=$(expected layered_package)
    if rpm -q "$v" >/dev/null 2>&1 || command -v "$v" >/dev/null 2>&1; then
        fail "$v is still installed; the target image does not have it"
    fi
    ok "the layered package $v did not carry over"

    # D8
    [ "$(hostnamectl hostname 2>/dev/null || hostname)" = "$(expected hostname)" ] \
        || fail "hostname is $(hostname), not $(expected hostname)"
    case "$(readlink /etc/localtime)" in
        *"/$(expected timezone)") ;;
        *) fail "time zone is $(readlink /etc/localtime)" ;;
    esac
    grep -qx 'LANG=de_DE.UTF-8' /etc/locale.conf || fail "locale: $(cat /etc/locale.conf 2>&1)"
    grep -qx 'KEYMAP=de' /etc/vconsole.conf || fail "keymap: $(cat /etc/vconsole.conf 2>&1)"
    ok "hostname, time zone, locale and keymap"

    # D5
    [ "$(id -u "$ADMIN")" = "$(expected admin_uid)" ] || fail "$ADMIN has uid $(id -u "$ADMIN")"
    grep -qx wheel <<<"$(id -nG "$ADMIN" | tr ' ' '\n')" || fail "$ADMIN is not in wheel: $(id -nG "$ADMIN")"
    [ "$(getent shadow "$ADMIN" | cut -d: -f2)" = "$(expected admin_hash)" ] || fail "$ADMIN's password hash changed"
    grep -q '(ALL.*) ALL' <<<"$(sudo -l -U "$ADMIN")" || fail "$ADMIN cannot use sudo: $(sudo -l -U "$ADMIN" 2>&1)"
    [ "$(stat -c %u "/var/home/$ADMIN")" = "$(expected admin_uid)" ] || fail "/var/home/$ADMIN owner"
    local group gid
    for group in $DX_GROUPS; do
        gid=$(expected "group_$group")
        [ -n "$gid" ] || continue
        grep -qx "$ADMIN" <<<"$(getent group "$group" | cut -d: -f4 | tr ',' '\n')" \
            || fail "$ADMIN is not in $group: $(getent group "$group" || echo 'no such group')"
        [ "$(getent group "$group" | cut -d: -f3)" = "$gid" ] || fail "$group gid changed from $gid"
    done
    ok "second administrator: uid, wheel, password, sudo, home owner and DX groups"

    # D6
    systemctl start "user@$(expected admin_uid).service"
    wait_for_user_bus "$(expected admin_uid)"
    local before=$failures
    as_admin podman container exists "$(expected container)" || fail "podman container $(expected container) is gone"
    if ! as_admin podman start --attach "$(expected container)"; then
        fail "podman container $(expected container) does not run"
        # Tell a migration loss from a target that cannot run rootless
        # containers at all, and show the labels that the container keeps.
        if as_admin podman run --rm "$CONTAINER_IMAGE" true; then
            echo "  a container created on this system runs; only the migrated one fails"
        else
            echo "  a container created on this system fails too"
        fi
        echo "  SELinux: $(getenforce 2>/dev/null || echo 'no getenforce'); selinuxfs: $(ls /sys/fs/selinux/enforce 2>&1)"
        as_admin podman inspect --format 'MountLabel={{.MountLabel}} ProcessLabel={{.ProcessLabel}}' "$(expected container)" || true
    fi
    v=$(expected distrobox)
    if [ -n "$v" ]; then
        as_admin podman container exists "$v" || fail "distrobox $v is gone"
        if command -v distrobox >/dev/null; then
            as_admin distrobox enter --name "$v" -- true || fail "distrobox $v does not enter"
        else
            echo "  this system has no distrobox command; the $v container is checked with podman only"
            as_admin podman start "$v" >/dev/null || fail "distrobox container $v does not start"
        fi
    fi
    # On a target with SELinux disabled, the first-boot repair cleared the
    # source's container labels (#167 D6).
    if [ ! -e /sys/fs/selinux/enforce ]; then
        jq -e '.classes[] | select(.class == "container-labels" and .status == "repaired")' \
            /var/lib/bootc-migrate/repair-log.json >/dev/null \
            || fail "the first-boot repair did not clear the container labels: $(jq -c '.classes[] | select(.class == "container-labels")' /var/lib/bootc-migrate/repair-log.json 2>&1)"
    fi
    [ "$failures" = "$before" ] && ok "rootless podman container runs; the distrobox enters; stale labels were cleared"

    # D10
    [ "$(as_admin gsettings get org.gnome.desktop.interface color-scheme)" = "$(expected color_scheme)" ] \
        || fail "dconf color-scheme: $(as_admin gsettings get org.gnome.desktop.interface color-scheme)"
    grep -q 'e2e-lived-in@projectbluefin' <<<"$(as_admin gsettings get org.gnome.shell enabled-extensions)" \
        || fail "enabled-extensions lost the user extension"
    [ -f "/var/home/$ADMIN/.local/share/gnome-shell/extensions/e2e-lived-in@projectbluefin/metadata.json" ] \
        || fail "user extension files are gone"
    ok "dconf settings and the user extension"

    # D7
    local name
    for name in $(expected nm_profiles); do
        [ "$(stat -c %a "/etc/NetworkManager/system-connections/$name.nmconnection")" = 600 ] \
            || fail "$name.nmconnection is missing or not mode 600"
        grep -qx "$name" <<<"$(nmcli -t -f NAME connection show)" || fail "NetworkManager has no $name profile"
    done
    ok "Wi-Fi and VPN profiles"

    # D9
    grep -qxF "$(expected chrony_line)" /etc/chrony.conf || fail "chrony.conf edit lost"
    ok "chrony.conf edit"

    # D11
    grep -q "<Printer $(expected printer)>" /etc/cups/printers.conf || fail "CUPS printer lost"
    if command -v lpstat >/dev/null; then
        lpstat -v "$(expected printer)" || fail "CUPS does not list $(expected printer)"
    fi
    ok "CUPS printer"

    # D12
    [ "$(cat /etc/ssh/ssh_host_*_key.pub | sha256sum | cut -d' ' -f1)" = "$(expected ssh_host_keys)" ] \
        || fail "SSH host keys changed"
    ok "SSH host keys unchanged"

    # D3
    v=$(expected brew)
    if [ -n "$v" ]; then
        [ "$(sha256sum /var/home/linuxbrew/.linuxbrew/bin/brew | cut -d' ' -f1)" = "$v" ] \
            || fail "Homebrew's brew changed or is gone"
        ok "Homebrew prefix kept"
    fi
    if [ "$failures" -gt 0 ]; then
        echo "FAIL: $failures lived-in item(s) did not survive the migration"
        exit 1
    fi
    ok "lived-in fixture survived the migration"
}

case "$MODE" in
    layer) layer ;;
    seed) seed ;;
    assert) assert_lived_in ;;
    *) echo "usage: lived-in.sh layer|seed|assert" >&2; exit 2 ;;
esac

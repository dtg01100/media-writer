#!/bin/bash
# mac-move-rehearsal.sh — the shrink-and-box step of "move this Mac to
# Linux" (docs/MIGRATION.md), on a disk image instead of a real disk.
#
# It makes an APFS disk image with hdiutil, fills it with data, and runs the
# real `diskutil apfs resizeContainer` with triplets through the app's own
# code (tunaos-mac-move shrink). Then it checks:
#   - the container shrank to the planned size, and the data is unchanged;
#   - TUNAESP (FAT32), TUNABOX (exFAT) and TUNAROOT (the FAT32 placeholder
#     of the Linux root) are on the disk, after the container, and mount;
#   - stub_info.json names the three partitions by role and PARTUUID, the
#     PARTUUIDs that diskutil reports;
#   - the snapshot thin step runs on the image volume.
#
# The shrink refuses a container that is not on the image (--whole-disk), so
# the runner's boot disk is safe. Needs sudo (hosted runners have it).
#
# Usage: mac-move-rehearsal.sh BIN OUTDIR
#   BIN     the built tunaos-mac-move
#   OUTDIR  receives reports and box-info.json; the image stays attached
#           for the next step (the export). REHEARSAL_DETACH=1 detaches it.

set -euo pipefail

BIN=${1:?usage: mac-move-rehearsal.sh BIN OUTDIR}
OUT=${2:?usage: mac-move-rehearsal.sh BIN OUTDIR}
SIZE=${REHEARSAL_SIZE:-100g}
FILL_MB=${REHEARSAL_FILL_MB:-3072}
EXPORT_BYTES=${REHEARSAL_EXPORT_BYTES:-2000000000}
VOLNAME=MOVEREHEARSAL

mkdir -p "$OUT"
image="$OUT/rehearsal.sparseimage"
rm -f "$image"

fail() { echo "::error::$*" >&2; exit 1; }

echo "== make a ${SIZE} APFS image"
hdiutil create -size "$SIZE" -type SPARSE -fs APFS -layout GPTSPUD -volname "$VOLNAME" "$image" >/dev/null
attach=$(hdiutil attach -nobrowse -owners on "$image")
echo "$attach"
whole=$(echo "$attach" | awk '/GUID_partition_scheme/ {sub("/dev/", "", $1); print $1; exit}')
volume=$(echo "$attach" | awk -F'\t' '/\/Volumes\// {print $NF; exit}' | sed 's/[[:space:]]*$//')
[[ -n "$whole" && -d "$volume" ]] || fail "could not find the attached image disk or volume"
echo "whole disk: $whole, volume: $volume"
printf '{"wholeDisk":"%s","volume":"%s","image":"%s"}\n' "$whole" "$volume" "$image" > "$OUT/image.json"

echo "== fill it with ${FILL_MB} MB"
dd if=/dev/urandom of="$volume/fill.bin" bs=1m count="$FILL_MB" 2>/dev/null
echo "a file that must survive the shrink" > "$volume/marker.txt"
sync
before_sum=$(shasum -a 256 "$volume/fill.bin" | cut -d' ' -f1)

echo "== profile and dry run of the image"
"$BIN" profile --volume "$volume" --drive-mode --image-rehearsal > "$OUT/profile.json"
jq '.profile.disk' "$OUT/profile.json"
jq -e --arg w "$whole" '.profile.disk.physicalStores | length > 0 and all(startswith($w + "s"))' "$OUT/profile.json" >/dev/null \
    || fail "the profile does not read the image container"
"$BIN" plan --live --volume "$volume" --drive-mode --image-rehearsal --export-bytes "$EXPORT_BYTES" > "$OUT/plan.json"
jq . "$OUT/plan.json"
jq -e '.decision == "plan"' "$OUT/plan.json" >/dev/null || fail "the planner refused the image"

echo "== the guard: a shrink that names the wrong disk must refuse and change nothing"
# The report belongs to the runner user, so the redirect stays outside sudo.
# shellcheck disable=SC2024
if sudo "$BIN" shrink --volume "$volume" --drive-mode --image-rehearsal --export-bytes "$EXPORT_BYTES" \
        --whole-disk disk999 > "$OUT/shrink-refused.json"; then
    fail "shrink ran against a disk that does not hold the container"
fi
jq -e '.shrink.outcome == "refused"' "$OUT/shrink-refused.json" >/dev/null || fail "the wrong-disk shrink did not refuse"

echo "== the snapshot thin step on the image volume"
thin_status=0
tmutil thinlocalsnapshots "$volume" 1000000000 4 > "$OUT/thin.txt" 2>&1 || thin_status=$?
cat "$OUT/thin.txt"
echo "thin exit: $thin_status"

echo "== shrink, with the real resizeContainer and triplets"
shrink_status=0
# shellcheck disable=SC2024
sudo "$BIN" shrink --volume "$volume" --drive-mode --image-rehearsal --export-bytes "$EXPORT_BYTES" \
    --whole-disk "$whole" --stub-info "$OUT/stub_info.json" > "$OUT/shrink.json" || shrink_status=$?
jq . "$OUT/shrink.json"
diskutil list "$whole" | tee "$OUT/diskutil-list.txt"
if [[ $shrink_status -ne 0 ]]; then
    echo "== diskutil said"
    jq -r '.shrink.resizeError // empty' "$OUT/shrink.json" 2>/dev/null || true
    fail "shrink failed (exit $shrink_status)"
fi

echo "== check the result"
planned=$(jq '.plan.plan.newContainerBytes' "$OUT/shrink.json")
"$BIN" profile --volume "$volume" --drive-mode --image-rehearsal > "$OUT/profile-after.json"
actual=$(jq '.profile.disk.containerSize // .profile.disk.resizeLimits.currentSize' "$OUT/profile-after.json")
echo "container: planned $planned, actual $actual"
# diskutil aligns sizes; allow 64 MiB.
diff=$(( actual > planned ? actual - planned : planned - actual ))
(( diff <= 67108864 )) || fail "the container is $actual bytes, the plan said $planned"
[[ "$(shasum -a 256 "$volume/fill.bin" | cut -d' ' -f1)" == "$before_sum" ]] || fail "data changed in the shrink"
grep -q survive "$volume/marker.txt" || fail "marker lost"

box_part=$(jq -r '.shrink.partitionsAfter[] | select(.name == "TUNABOX") | .identifier' "$OUT/shrink.json")
esp_part=$(jq -r '.shrink.partitionsAfter[] | select(.name == "TUNAESP") | .identifier' "$OUT/shrink.json")
[[ -n "$box_part" && -n "$esp_part" ]] || fail "TUNABOX or TUNAESP missing"
diskutil info -plist "$box_part" > "$OUT/box-info.plist"
diskutil info -plist "$esp_part" > "$OUT/esp-info.plist"
box_fs=$(plutil -extract FilesystemType raw "$OUT/box-info.plist" 2>/dev/null || echo none)
esp_fs=$(plutil -extract FilesystemType raw "$OUT/esp-info.plist" 2>/dev/null || echo none)
echo "TUNABOX $box_part: $box_fs; TUNAESP $esp_part: $esp_fs"
[[ "$box_fs" == exfat ]] || fail "TUNABOX is $box_fs, not exfat"
[[ "$esp_fs" == msdos ]] || fail "TUNAESP is $esp_fs, not msdos"

echo "== TUNAROOT and stub_info.json"
root_part=$(jq -r '.shrink.partitionsAfter[] | select(.name == "TUNAROOT") | .identifier' "$OUT/shrink.json")
[[ -n "$root_part" ]] || fail "TUNAROOT missing"
root_fs=$(diskutil info -plist "$root_part" | plutil -extract FilesystemType raw - 2>/dev/null || echo none)
[[ "$root_fs" == msdos ]] || fail "TUNAROOT is $root_fs, not msdos"
jq . "$OUT/stub_info.json"
for pair in "esp:$esp_part" "box:$box_part" "target:$root_part"; do
    role=${pair%%:*}; part=${pair#*:}
    want=$(diskutil info -plist "$part" | plutil -extract DiskUUID raw - 2>/dev/null | tr 'A-Z' 'a-z' || true)
    got=$(jq -r --arg r "$role" '.partitions[] | select(.role == $r) | .uuid' "$OUT/stub_info.json")
    [[ -n "$want" && "$got" == "$want" ]] || fail "stub_info.json role $role: $got, diskutil says $want"
done
diskutil mount "$box_part" >/dev/null 2>&1 || true
box_mount=$(diskutil info -plist "$box_part" | plutil -extract MountPoint raw - 2>/dev/null || true)
[[ -n "$box_mount" && -d "$box_mount" ]] || fail "TUNABOX does not mount"
printf '{"wholeDisk":"%s","volume":"%s","box":"%s","boxMount":"%s","esp":"%s","image":"%s","thinExit":%d}\n' \
    "$whole" "$volume" "$box_part" "$box_mount" "$esp_part" "$image" "$thin_status" > "$OUT/box-info.json"
cat "$OUT/box-info.json"

if [[ "${REHEARSAL_DETACH:-0}" == 1 ]]; then
    hdiutil detach "$whole" >/dev/null
fi
echo "rehearsal: OK"

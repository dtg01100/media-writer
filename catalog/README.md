# Shared Migrate catalog

## Scope in this fork

This fork (`projectbluefin/media-writer`) targets **Bluefin Dakota**
(`ghcr.io/projectbluefin/dakota*`) on Windows and Linux only. Do not add or
retarget `ghcr.io/ublue-os/*`, TunaOS, or `macos-arm64` entries in this fork.

One catalog for the "Move this computer to Bluefin Dakota" mode of every Bluefin Media
Writer app: one logical image per entry, offered per platform.

| Platform key | App | Consumes it through |
|---|---|---|
| `windows-x86_64` | `../windows/` (wootc) | `windows/app/catalog_sync.py` → `windows/app/data/images.json` |
| `macos-arm64` | `../macos/` (Bootsahi) | `macos/scripts/sync-catalog.py` → app `catalog.json` + `docs/harness-results.json` |
| `linux` | `../linux/` (bootc-migrate) | embedded as `linux/tunaos_media_writer/data/catalog.json` |

Each consumer's generator has a `--check` mode, so a catalog edit that is not
regenerated fails that app's CI. The "Write a USB installer" targets do not
live here: the helper's `catalog` subcommand reads them from iso.tunaos.org.

## Contents

- `schema/catalog.schema.json` — catalog shape.
- `catalog.json` — the catalog. Seeded from wootc's `app/data/images.json`,
  Bootsahi's `catalog.json` + `docs/harness-results.json`, and the published
  images of bootc-migrate `catalog/sources.json` at `8c9b551` (the `linux` blocks).
- `scripts/validate-catalog.py` — schema plus the rules a schema cannot express.

```bash
pip install -r requirements.txt
just check        # validate + tests
```

## The offer gate

An image is offered only when its platform block carries evidence:

- **Windows:** `status: green` requires `evidence.ref`. `experimental` is the fail-safe default.
- **macOS:** `verified: true` requires `evidence.ref`, `passRate` and `date`, and `passRate`
  must be a clean `N/N` with N > 0. `cosign` must name a signer in `trustedSigners`, because
  the bootstrap agent refuses any other at first boot, after the disk is repartitioned.
- Refs must carry an explicit tag or digest, never `:latest`.

Never set `green` or `verified` from tag enumeration or a green build. Link the run.

## Order

The apps show entries in catalog order. Put the most proven entries first:
entries that are `green` on Windows, then entries that are `verified` on macOS,
then all other entries (experimental). Keep the order inside each group.
`validate-catalog.py` fails when an entry comes after a less proven one.

## Display names

Every app names a system with the same rule. One system has one name in every
app. Put the desktop first for TunaOS images. Put the product name first for
other products.

| Image | Title | Subtitle | Example |
|---|---|---|---|
| TunaOS (`imageRef` starts with `ghcr.io/tuna-os/`) | "<app brand> `desktopName` (`distinguisher` base)" | "Based on `base`" | "Bluefin GNOME (Fedora base)", "Based on Fedora 44" |
| TunaOS, the only image with its desktop | "<app brand> `desktopName`" | "Based on `base`" | "Bluefin Tuna Desktop", "Based on GNOME OS (composefs)" |
| Other products (Bluefin, Aurora, Bazzite, Dakota) | "`name`" | "`desktopName`, based on `base`" | "Bluefin", "GNOME, based on Universal Blue (Fedora)" |

- `name` is the code name of a TunaOS image, for example "Bonito". It is never
  in the title or the subtitle. An app can show it as small detail text, for
  example "Code name: Bonito".
- `distinguisher` is a short, plain base name. Two TunaOS images with the same
  desktop each carry one. `validate-catalog.py` makes sure that each such
  image has one and that no two titles are the same. An image with a unique
  desktop has none.
- No entry is "recommended". The apps show all entries in the same way.
- "Write a USB installer" uses the same order: "Bluefin GNOME · based on Fedora 44".
  The desktop and base labels come from the helper's `catalog` event.
- Each projection keeps `name`, `desktopName`, `distinguisher` and `base`, so
  that each app can apply the rule.

## Notes

- Linux blocks need no gate field: `bootc-rebase scan` checks the host
  against the image before anything changes.
- Windows blocks were seeded from wootc `app/data/catalog-policy.json` at
  tuna-os/wootc@7e93328: its `evidence.run` IDs became wootc run URLs. wootc
  kept `bluefin`, `aurora` and `bazzite` green with no recorded run; their
  evidence here is the run wootc `docs/status.md` links for each (GUI-driven
  runs from 2026-08-22, 2026-08-23 and 2026-10-15).
- Entry-level fields (`name`, `base`, `family`, `backend`) come from wootc.
  Bootsahi's wording is kept as `macos-arm64.description`. `grouper-gnome`'s
  `backend: composefs` is the amd64 image's; the Asahi build has not been
  probed.

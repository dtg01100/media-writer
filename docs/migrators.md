# One migration process for Windows and Linux

The Windows and Linux apps move a computer to **Bluefin Dakota**
(`ghcr.io/projectbluefin/dakota*`). macOS is not supported in this fork, and
non-Dakota images (`ublue-os/*`, TunaOS) and Anaconda are not supported. This
page sets one process and one feature list for the supported apps. Each app
keeps its own engine. The person sees the same steps, the same choices and the
same words on every supported platform.

Status words follow `AGENTS.md`: **proven** has a run id, **unproven** has
code without a passed run, and **absent** has no code.

## The process

| Step | What the person sees | Rule for every app |
|---|---|---|
| 1. Check | "Can this computer move to Bluefin Dakota?" | Read only. Each refusal has a code and one plain sentence. |
| 2. Choose | System, account, and how to switch | Same catalog (`catalog/catalog.json`), same three switch modes. |
| 3. Prepare | Progress while the old system still runs | The old system stays the default. Cancel leaves no change. |
| 4. Switch | One restart | Mode decides the default after the restart. |
| 5. Settle in | The new system, with files and account | Undo works from both systems until step 6. |
| 6. Finish | "Free the space of the old system" | One-way. A separate, explicit confirmation. |

## The three switch modes

| Mode | After the restart | Old system | Who picks it |
|---|---|---|---|
| Try first | A one-time start of Bluefin Dakota. The next restart returns to the old system. | Untouched; default | The default for a first-time user |
| Switch now, keep the old system | Bluefin Dakota is the default. | Kept, with a "Previous system" start entry | A person who does not want a trial |
| Switch now, replace the old system | Bluefin Dakota is the default. | Removed after the files move over | A person who wants no way back |

"Switch now, replace" is "Switch now, keep" plus step 6 right away. The
engines therefore need two parts: a direct switch, and a finish step.

## Where each app stands

| Part | Windows (`windows/`) | Linux (`linux/`, `bootc-migrate/`) |
|---|---|---|
| Check | Proven. Refusal codes in `app/headless_managed.go`. | Unproven for package hosts. The engine has the checks; the app refuses every host without bootc. |
| Try first | Proven: VM, then a one-time native start. Hosted run 46935387773. | Unproven: composefs to ostree only. Absent for package hosts. |
| Switch now, keep | Proven: the one-time deployer start. Run 38844455285 in tuna-os/wootc. The Windows default stays. | Unproven: `bootc install to-existing-root` with a "Previous system" entry. The e2e cells fail in the harness before the switch. |
| Switch now, replace | Absent. `wootc-go-native --reclaim` refuses. | Absent ([#378](https://github.com/tuna-os/bootc-migrate/issues/378)). |
| Undo before step 6 | Proven: the one-time start returns to Windows. Manage page in the app. | Unproven: `bootc-rebase undo`. No undo in the app. |
| Account | A new account, with name and full name from Windows | The existing accounts carry over |
| Files | Folders, browsers, Wi-Fi, Office, Steam and WSL | `/home` and `/var` stay in place |
| Secure Boot | Shim check; MOK request from Windows (run 46959737137) | Shim check; MOK absent |
| Admin rights | UAC for each change | `pkexec` |
| Progress | JSON-RPC events with percent | Text, read with patterns |

## Work to align the apps

The list follows the order of the work. Each item is one PR.

1. Linux: fix the package-install e2e harness, so that the cells reach the
   switch.
2. Linux: offer package hosts in the app, with "Switch now, keep" through the
   `bootc-rebase` package route.
3. Linux: add the finish step for package hosts (#378). Then offer "Switch
   now, replace".
4. All: one format for progress events. The Linux engine gets JSON line events with
   `step`, `percent` and `message`.
5. All: the three mode names and their help text come from one shared file, so
   the words match.
6. Windows: offer "Switch now, keep" next to "Try first" in the WinUI app. The
   deployer path already does the switch.
7. Windows: the finish step on the same disk. The engine plans it today, but
   does not run it.

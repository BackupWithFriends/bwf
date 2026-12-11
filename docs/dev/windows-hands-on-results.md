# Windows hands-on checks: results

- Date: 2026-12-10
- Windows: Windows 11 IoT Enterprise LTSC 2024, 24H2, build 26100.10248
  (the registry's ProductName says "Windows 10", as it does on all
  Windows 11 builds)
- Machine: the owner's own PC, not a VM or Sandbox (the owner chose this
  in the conversation; neither Hyper-V nor Windows Sandbox was installed).
  The owner's existing per-user bwf (0.0.268) was uninstalled first and
  its data folders were moved aside and put back afterwards.
- bwf: `bwf/0.0.0+dev.484.g2ce31058f797` (MSI version 0.0.484)
- MSIs: artifact `windows-msis` of `windows.yml` run 48662436667 on
  `main` at 2ce3105 (started for this pass). In that run the job
  `windows-service` passed; the job `test (windows-latest)` failed in
  `go test` on `TestControlHoldResendIsNoOp` (internal/daemon), which is
  unrelated to the MSIs.
- Done by a computer-use agent with the owner clicking every UAC prompt
  (the agent cannot) and sending two screenshots of windows the agent
  could not see.

## Summary

| Check | Result | Note |
|---|---|---|
| A1 install user.msi | pass, finding 1 | no administrator prompt, no error, installs into `%LocalAppData%\Programs\bwf\`; but no wizard pages at all |
| A2 after install | pass | Start menu "bwf", tray and `bwfd` start from it, `bwf status` works in a new terminal, user `PATH` has the folder, `bwfd.log` exists |
| A3 tray Stop/Start | pass | Stop: `bwfd` gone within 5 s, menu then offers "Start bwf"; Start: `bwfd` back, `bwf status` answers |
| A4 upgrade while running | pass | `user-again.msi` stopped `bwfd` over the local API and closed the tray, no files-in-use or restart dialog, started nothing; same client afterwards |
| A5 downgrade refused | pass | "A newer version of bwf is already installed." |
| A6 system.msi refused | pass | "bwf is already installed for this user; uninstall it first.", no UAC prompt before it |
| A7 uninstall from Settings | **fail**, finding 2 | tray, `bwfd`, Start menu entry, autostart gone, data kept, no dialog; **the folder stays in the user `PATH`** |
| B1 install system.msi | pass | one UAC prompt, installs into `%ProgramFiles%\bwf\`, no pages (as A1) |
| B2 service | pass | running, Automatic, LocalSystem; `sc qfailure`: restart 10000/10000/60000 ms, reset 86400 s. Log file not checked (needs an elevated shell) |
| B3 firewall | pass | "bwf (bwfd)", inbound, allow, UDP, `C:\Program Files\bwf\bwfd.exe`, profile Any |
| B4 tray and CLI, not elevated | pass, deviation | tray started from the all-users Start menu entry instead of a sign-out and in (that would have ended the agent's session); `bwf status` and `bwf settings` work in a normal terminal |
| B5 Stop/Start via UAC | pass, findings 3 and 4 | UAC names `sc.exe` (Microsoft Windows); Stop and Start work; refused prompt: "Could not start bwf: an administrator's consent is needed", service unchanged |
| B6 same version again | pass | `system-again.msi`: no files-in-use or restart dialog, service stopped and running again afterwards, same server key, tray closed |
| B7 downgrade and user.msi refused | pass | "A newer version of bwf is already installed." and "bwf is already installed for all users; uninstall it first." |
| C1-C5 standard account | skipped | the agent cannot type into the elevated terminal or sign in as another account; the owner chose to skip. CI's `windows-service.ps1` covers the access rules |
| C1-C4 standard account, second pass (2026-12-11, in a VM) | pass, deviation | done as `bwfci` with `runas` from the administrator's desktop instead of a second sign-in. C1: the tray shows the status and "Status only: an administrator of this computer manages bwf", no Open, Stop or Start. C2: `bwf status` works; `bwf invite --quota 1G` answers "Only an administrator of this computer can do this." and exits 1. C3: `%ProgramData%\bwf` admits only SYSTEM and Administrators (`cmd` prints "File Not Found" for the listing it may not read). C4: not applicable, the tray offers no pages. C5: account deleted |
| D uninstall system MSI | **fail**, finding 2 | UAC prompt, then service, firewall rule, `%ProgramFiles%\bwf`, Start menu entry and HKLM autostart gone, `%ProgramData%\bwf` kept; **`C:\Program Files\bwf\` stays in the system `PATH`** |

## Findings

### 1. The MSIs have no dialog pages (A1, B1)

Double-clicking `user.msi` shows only Windows Installer's progress window
for about 10 seconds: no welcome page, no licence, no "finished" page, and
nothing starts afterwards, so a person is not told where bwf went or
that it is now in the Start menu. `system.msi` is the same after its UAC
prompt. The MSIs have no `Dialog` table (wixl builds). Expected: "every
page readable"; there are none. Probably acceptable, but worth a decision:
at least a final message or starting the tray after a per-user install.

**Addressed after this pass** (DECISIONS.md, "The MSIs start the tray
and open the first-run page"): after an interactive install, upgrade or
repair both MSIs start the tray, which opens bwf's first-run page in the
browser while setup is not finished. Still no dialog pages.

No SmartScreen warning appeared: files fetched with `gh run download`
carry no mark of the web, so the "Windows protected your PC" step was
not seen in this pass.

### 2. Uninstall leaves the bwf folder in `PATH` (A7, D)

After uninstalling either MSI from Settings, its folder is still in
`PATH`:

```
user PATH bwf: C:\Users\<user>\AppData\Local\Programs\bwf\     (after A7)
system PATH bwf: C:\Program Files\bwf\                          (after D)
```

The `Environment` tables of the built MSIs:

```
user.msi    Name =PATH    Value [~];[INSTALLDIR]
system.msi  Name =*PATH   Value [~];[INSTALLDIR]
```

`packaging/windows/bwf-user.wxs` and `bwf-system.wxs` line 115 say
`Permanent="no" Part="last" Action="set"`. In the Environment table a
value is removed at uninstall only when the name carries the `-` prefix.
The pinned wixl (msitools 0.106) inverts `Permanent`: it writes `-` only
for `Permanent="yes"` (fixed upstream after 0.106, msitools commit
28ad4bc529).

**Fixed after this pass** (DECISIONS.md, "MSI PATH removed on
uninstall"): the wxs files say `Permanent="yes"`, `msi-build.sh` checks
for `=-PATH` / `=-*PATH`, and `windows-service.ps1` checks both PATHs
after uninstall. A copy of this run's `user.msi` with the row set to
`=-PATH` removed the folder from the user PATH on this PC.
CI run 48775898229 then built both MSIs from the fixed files and
checked that their uninstalls remove the user and system PATH entries.

### 3. `bwf status` names the per-user socket when the service is stopped (B5)

With the system MSI installed and the service stopped, in a normal
terminal:

```
bwf: bwfd is not running (no socket at C:\Users\<user>\AppData\Local\bwf\bwfd.sock)
```

While the service runs, `bwf` finds `C:\ProgramData\bwf\bwfd.sock`. When
it is stopped, the message points at a per-user path that has nothing to
do with this install. Expected something like "the bwf service is
stopped" or the service's socket path.

**Fixed after this pass:** with the system install on the computer
(`%ProgramFiles%\bwf\bwfd.exe`; on macOS the LaunchDaemon's plist) and
no per-user `bwfd`, the CLI names the system socket even while the
service is stopped, and says: "the bwf service (bwfd) is stopped (no
socket at ...). Start it with "Start bwf" in the tray, or as an
administrator: sc start bwfd".

### 4. The tray points at a log a non-elevated administrator cannot open (B5)

The tray shows `Log: C:\ProgramData\bwf\logs\bwfd.log` (screenshot
`B5-refused.png`), but opening that path as the administrator without
elevation is denied (`Test-Path` in a normal terminal: access denied).
Minor: the hint could say it needs an administrator, or the tray could
open it elevated.

**Fixed after this pass:** when the tray's account cannot open the log,
the line reads "Log (for an administrator, elevated): PATH".

### 5. The firewall prompt of the per-user install (second pass)

The first start of a per-user `bwfd.exe` brings Windows Firewall's "Do you
want to allow public and private networks to access this app?" (publisher
"Unknown": the build is unsigned). **Cancel** makes two inbound **Block**
rules for that `bwfd.exe`. Measured in the VM with those rules: the client
connected to its server, backed up 1 GB, restored, survived a restart and
an MSI upgrade, and was still connected after 25 minutes; the server saw
it each minute. A client only makes connections out to its server, and the
firewall lets the answers in. The guide (05) now shows the prompt and says
that either answer works and Cancel is the safer one. Not changed in the
product: a per-user install cannot add a rule, and the system install adds
its own.

### 6. A restore on Windows was reported as failed (second pass) - fixed

restic 0.18 restores `C:\Users`' permissions onto the restored `C\Users`
(read only for normal users) and then cannot set that folder's timestamp:
"ignoring error for \C\Users: failed to restore timestamp ...: Access is
denied", exit 1, "There were 1 errors". Every file was restored, but bwf
showed the restore as failed. Fixed: such errors are warnings; any other
per-item error still fails a restore, and its message names the first.
The restore page also showed `C:\tC:\Users\me` as an example path
(fixed: `C:\t\C\Users\me`), and the restore form's example was a Linux
path on Windows (fixed).

### 7. The user cannot delete a restored folder (second pass) - fixed

The same restored `C\Users` keeps `C:\Users`' protected DACL, so
deleting the restore's folder as the user who restored it fails with
"Access is denied". The user owns the folders, so `icacls FOLDER /reset /T`
as that user fixes it (measured).

Fixed by the owner's decision of the same day: a restore is laid out by
backed-up folder (contracts §19.12.1), so `C\Users` is never created.
Measured with the new build in the VM: a whole restore of Desktop,
Documents and Pictures into `C:\Users\Public\rt3` gave `rt3\Desktop`,
`rt3\Documents` and `rt3\Pictures`, each with its own saved permissions
and time; no timestamp error; both test restores could be deleted by the
user. The same run found that every Documents folder's hidden junctions
(My Music, My Pictures, My Videos), and the VM's Desktop link, cannot be
recreated by a normal user ("A required privilege is not held by the
client"): before, that failed every whole restore of Documents; now each
is a warning, and a folder that fails no longer stops the others.

### 8. Smaller findings (second pass) - fixed

- The Start menu entry "bwf" has a generic icon, not bwf's (fixed:
  bwf-tray.exe carries bwf's icon; measured).
- The notification is labelled "bwf-tray.exe" with a generic icon (no
  application identity for the toast) (fixed: it is headed "Backup With
  Friends", from the exe's FileDescription, and shows bwf's icon;
  measured).
- A restore's restic errors are not in `bwfd.log` (fixed: a client's
  restore logs "restore done" or "restore failed" with the error, and
  every restore logs its warnings).
- The restore page shows restic's warning line as is, with doubled
  backslashes (fixed: Windows' `\\?\` prefix is taken out and Go-quoted
  paths are unquoted).
- The client's folder step offers "Docker volumes" on Windows (fixed: not
  on Windows and macOS clients).
- `bwf doctor` told an administrator to start bwf from the Start menu when
  the system service was stopped (fixed: it names the service and
  `sc start bwfd`).

### Observations, not failures

- The tray's status lines (disabled menu items) are light grey on white
  and came out blank in the agent's scaled screenshots; the owner's
  screenshot (`B5-menu-after-start.png`) shows them fine. Right after
  "Start bwf" the menu still said "Starting bwf." while the service was
  already running.
- On an unconnected client the schedule window changed at each start of
  `bwfd` (14:59-15:59, 12:39-13:39, 12:30-13:30, 10:03-11:03).
- A4 log, the installer asking `bwfd` to stop:
  `level=INFO msg="stopping: asked over the local API"`. The custom actions
  `BwfEndTrays`/`BwfEndBwfd` return 128 when nothing is left to end
  (marked continue), which is harmless.
- B6 log:
  `RESTART MANAGER: Detected that the service bwfd will be stopped due to
  a service control action authored in the package before the files are
  updated`, then `Installation completed successfully`.

## Notes for the next agent

- Start bwf, the tray and the installers from the Start menu or a normal
  terminal tab, never from a sandboxed agent shell: a `bwfd` started from
  the sandbox listened on a socket other processes could not use
  (`connect: An invalid argument was supplied`), and the sandbox shell
  saw a stale copy of `%LocalAppData%\bwf` and `HKCU`.
- Processes started from a terminal tab die when the tab closes.
- The tray icon lands in the hidden overflow; computer use could reach it
  only after setting `IsPromoted=1` under
  `HKCU\Control Panel\NotifyIconSettings\<id>` and restarting the tray
  (reset afterwards). The tray menu can be granted as the app "bwf".
- UAC prompts, elevated windows and Windows Installer message boxes
  cannot be driven by computer use; the person has to click them.

## Screenshots

In `docs/dev/windows-hands-on/`: `A3-menu-running.png`,
`A3-menu-stopped.png` (agent captures, status lines washed out),
`B5-menu-after-start.png`, `B5-refused.png`, `B7-downgrade.png`,
`B7-user-refused.png` (owner's screenshots).

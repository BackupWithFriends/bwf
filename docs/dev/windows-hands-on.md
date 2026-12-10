# Windows hands-on checks (handoff for a computer-use agent)

For an agent with computer use (screenshots, mouse, keyboard) on a
Windows 11 PC, or for a person. It checks what CI cannot: the installers'
own windows, the UAC prompts, the tray, and bwf while someone is signed
in. CI already installs, upgrades and removes both MSIs unattended
(`/qn`) and checks the service and the access rules (`windows.yml`, job
`windows-service`, script `test/winsvc/windows-service.ps1`). Do not
repeat that; look at what a person sees.

Background: contracts §35 ("Windows and macOS servers, and all-users
clients"), the user guide §4.2 and §4.2.1, `DECISIONS.md` sections
"Windows and macOS servers" (owner decision, slice 2) and "MSI tables
sorted by key".

## Ground rules

- **Use a disposable Windows.** A Hyper-V virtual machine with a
  checkpoint, or Windows Sandbox (Settings, System, Optional features,
  "Windows Sandbox"; everything is gone when it closes). The system MSI
  installs a service running as LocalSystem, changes the firewall and the
  system `PATH`, and the checks create a local account. **Do not run them
  on the owner's everyday Windows** unless the owner says so in this
  conversation. If bwf is already installed there, leave it alone.
- Act only on bwf: its installers, its tray, `bwf`/`bwfd`, the service
  `bwfd`, the firewall rule "bwf (bwfd)", and the test account you make.
  Change no other setting, account or program. Do not turn off UAC,
  SmartScreen, Defender or the firewall to get past a step: a step that
  needs that is a finding.
- No secrets in screenshots or in the report: connection codes
  (`bwfdev1:...`, `bwfdev2:...`), invite codes, sign-in links, setup
  tokens, passwords, recovery sheets. Crop or leave them out.
- No personal data in the report or in commits: no names, e-mail
  addresses, computer or host names, user names other than the test
  account `bwfci`. Say "the administrator account", "the VM".
- Git (only if you commit): commit messages short and plain, **with no
  trailer lines** (no Co-Authored-By, no model name, no session link).
  Never `git add -A`. Never push to `main`: push to `wip/windows-hands-on`
  (`wip/` branches start no CI). Do not change anything marked as an
  owner decision, or plan §15, without asking the owner.
- GitHub Actions minutes are scarce (Windows counts twice, macOS ten
  times). Start at most one workflow run, the one in "Getting the
  installers", and only if no usable artifact exists.
- When something is unclear or a step would need a risky action, stop
  and ask the owner instead of guessing.

## Getting the installers

You need the six MSIs that CI builds (artifact `windows-msis`):
`user.msi`, `system.msi` (this commit's version), `user-again.msi`,
`system-again.msi` (the same version, another ProductCode), and
`user-old.msi`, `system-old.msi` (version 0.0.1, for upgrades).

1. On a machine with `gh` signed in to the repository
   `BackupWithFriends/bwf`, find the newest successful `windows.yml` run
   on `main`:
   `gh run list -R BackupWithFriends/bwf --workflow windows.yml --branch main --status success --limit 1`
2. If there is one from the current `main` (or close enough: compare its
   commit with `git log -1 origin/main`), download it:
   `gh run download RUNID -R BackupWithFriends/bwf -n windows-msis -D msis`
3. If there is none, start one (this is the one allowed run):
   `gh workflow run windows.yml -R BackupWithFriends/bwf --ref main`,
   wait for it (`gh run watch`), then download as in step 2.
4. Copy the folder into the VM or the Sandbox. After installing, note
   the version with `bwf version`.

The MSIs are unsigned: SmartScreen says "Windows protected your PC".
Choose "More info", then "Run anyway". That is expected; note the
wording if it differs.

## Checks

Do them in order in one VM (restore the checkpoint where it says so).
For each, record: what you did, what you saw (a screenshot of the window
where it matters), and **pass** or **fail** with the reason. "Expected"
is what the docs promise; anything else is a finding, also when it is
only a confusing word.

### A. The user MSI (one person's laptop)

Sign in as a standard (non-administrator) account if the VM has one;
otherwise as the administrator, and say so.

1. **Install with the installer's windows.** Double-click `user.msi`.
   Expected: no administrator prompt (it installs per user), every page
   readable, no "Error 2xxx", an install into
   `%LocalAppData%\Programs\bwf\`. Screenshot each page.
2. **After install.** "bwf" is in the Start menu. The tray icon appears
   (at once or after "bwf" from the Start menu). In a **new** terminal,
   `bwf status` works (the installer added the folder to the user `PATH`).
   `%LocalAppData%\bwf\bwfd.log` exists.
3. **The tray.** Open its menu (screenshot). Choose "Stop bwf": expected
   "bwf is stopped." in the menu and no `bwfd.exe` in Task Manager
   within 30 s. Choose "Start bwf": `bwfd.exe` runs again and
   `bwf status` answers.
4. **Upgrade while bwf runs** (not tested anywhere yet). With the tray
   and `bwfd` running, start a backup if you can make one quickly (see
   `docs/dev/screenshots-windows.md` for a test file; a backup needs a
   server, so skip that part if there is none), then double-click
   `user-again.msi`. Expected (user guide §4.2 "Upgrading"): the
   installer closes the tray and stops `bwfd` by itself, replaces the
   programs without a "files in use" or "restart needed" dialog, and
   starts nothing afterwards. Then start "bwf" from the Start menu:
   the tray and `bwfd` come back, `bwf status` works, and the data in
   `%LocalAppData%\bwf` is still there (the client is still set up).
   Record exactly any dialog that appears.
5. **Downgrade refused.** Double-click `user-old.msi`. Expected: refused
   with "A newer version of bwf is already installed."
6. **The other installer refused.** Double-click `system.msi`. Expected:
   refused (after the administrator prompt, if one comes) with a message
   that bwf is already installed for this user.
7. **Uninstall from Settings.** Settings, Apps, Installed apps, "bwf",
   Uninstall. Expected: the tray closes, `bwfd` stops, no "files in use"
   dialog; afterwards no `bwf` Start menu entry, no tray at the next
   sign-in, and **the bwf folder is gone from the user `PATH`** (check
   in a new terminal: `$env:Path -split ';'`, and in System Properties,
   Environment Variables). `%LocalAppData%\bwf` is kept.

### B. The system MSI (a server, or a computer shared by several people)

Restore the checkpoint (or start a new Sandbox). Sign in as an
administrator account (UAC on, as it is by default).

1. **Install with the installer's windows.** Double-click `system.msi`.
   Expected: one UAC prompt, readable pages, an install into
   `%ProgramFiles%\bwf\`. Screenshot each page and the UAC prompt.
2. **The service.** `services.msc`: "bwf (Backup With Friends)" running,
   startup type Automatic, log on as Local System. Its Recovery tab
   says "Restart the Service" for all three failures (bwfd sets these
   itself at start; the tab shows whole minutes, so 10 s reads as 0):
   check the exact values with `sc qfailure bwfd` in an administrator
   terminal: restart after 10000, 10000 and 60000 ms, reset after
   86400 s. `%ProgramData%\bwf\logs\bwfd.log` exists; a standard
   account cannot open `%ProgramData%\bwf` (check in part C).
3. **Firewall.** Windows Defender Firewall with Advanced Security,
   Inbound Rules: "bwf (bwfd)", allow, UDP, program
   `%ProgramFiles%\bwf\bwfd.exe`, all profiles.
4. **The tray, administrator not elevated.** The tray starts at sign-in
   (sign out and in once). Its menu shows everything (screenshot). In a
   normal (not "Run as administrator") terminal `bwf status` works, and
   so does `bwf settings` (reading the settings needs an administrator;
   change nothing, and do not pair or invite anyone).
5. **Stop and Start from the tray: the UAC prompt** (not tested anywhere
   yet). Choose "Stop bwf". Expected: a UAC consent prompt for `sc.exe`
   (screenshot it: say what program and publisher it names), then the
   service stops and the menu says "bwf is stopped.". Choose "Start
   bwf": the prompt again, then the service runs. Then **refuse** the
   prompt once ("No"): expected a clear message in the tray that an
   administrator's consent is needed, and the service state unchanged.
6. **Same version again, and an upgrade.** Run `system-again.msi` while
   the service runs and the tray is open. Expected: no "files in use" or
   restart dialog, the tray closes and the service is running again
   afterwards, `bwf status` works, `%ProgramData%\bwf` unchanged.
   (CI checks `system-old.msi` then `system.msi` unattended; here only
   the windows matter.)
7. **Downgrade and the other installer refused.** `system-old.msi`:
   "A newer version of bwf is already installed." `user.msi`: refused
   with a message that bwf is already installed for all users.

### C. A standard account on the shared computer

Still with the system MSI installed. Create a local standard account in
an **administrator** terminal:
`net user bwfci <a password of at most 14 characters> /add`
(remember the password only for this test; do not write it into the
report). Sign in as `bwfci` (sign out, or use "Switch user").

1. **The tray, status only.** The tray starts at sign-in. Its menu shows
   the status and hides or disables what needs an administrator
   (screenshot). Nothing in it offers to stop or start the service in a
   way that would fail confusingly.
2. **The command line.** In a terminal as `bwfci`: `bwf status` works;
   any change (for example `bwf invite --quota 1G`) answers
   "Only an administrator of this computer can do this." and exits 1.
3. **The data folder.** `dir %ProgramData%\bwf` as `bwfci`: access
   denied.
4. **Web pages.** If the tray offers the web pages, open them as
   `bwfci`: note what is shown (the web pages have their own sign-in;
   record whether anything there lets a standard account change
   settings without it).
5. Sign out of `bwfci`; as the administrator: `net user bwfci /delete`.

### D. Uninstall the system MSI

As the administrator, Settings, Apps, Installed apps, "bwf (all users)",
Uninstall. Expected: UAC prompt, then the service is gone from
`services.msc`, the firewall rule "bwf (bwfd)" is gone, the tray does not
start at the next sign-in for any account, `%ProgramFiles%\bwf` is gone,
**the folder is gone from the system `PATH`**, and `%ProgramData%\bwf` is
kept.

## Report

Write `docs/dev/windows-hands-on-results.md` with: the date, the Windows
edition and build (`winver`), VM or Sandbox, the bwf version and the
`windows.yml` run the MSIs came from, then one line per check (A1...D)
with pass, fail or skipped and why, and below that each finding:
what happened, what was expected, the screenshot file name, and the log
lines that matter (`%LocalAppData%\bwf\bwfd.log`,
`%ProgramData%\bwf\logs\bwfd.log`, and for an installer problem a log
made with `msiexec /i FILE.msi /l*v install.log`; such a log is large:
quote only the lines around "Return value 3" or the error). Put the
screenshots in `docs/dev/windows-hands-on/` as PNG, cropped to the window,
named `A1-welcome.png` and so on.

Commit the results and screenshots on the branch `wip/windows-hands-on`
and push it, or, if you cannot push, give the owner the report text and
the screenshots. Do not fix product code in this pass: report.

## Later: WiX research (only when the owner asks)

The owner plans to move the MSIs from `wixl` (msitools, built on Linux
in the release container) to WiX, and offered this Windows machine for
the research. That is a separate task; do not start it unless the owner
asks for it. When asked, the questions are: which WiX version (v4/v5,
the .NET tool `wix`) builds `packaging/windows/bwf-user.wxs` and
`bwf-system.wxs` with the fewest changes; whether WiX's
`MajorUpgrade`/`Upgrade`, `ServiceInstall`/`ServiceControl` and the
firewall custom actions (or the WiX Firewall extension) behave as the
`wixl` builds do in the checks above; whether it can build reproducibly
in the Linux release container (WiX v4+ runs on .NET; check whether it
runs on Linux at all, or whether releases would need a Windows build
step); and what the owner's choice would cost the release process
(`docs/dev/releasing.md`). Report findings; change nothing in
`packaging/` or `scripts/release.sh` without the owner's decision.

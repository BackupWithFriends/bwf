# Windows screenshots for the guides

Taken by a person or a computer-use agent on a Windows 11 PC, for the
human guides in `docs/guides/`. Retake them when the tray or the client's
pages change. Everything else (the server's web pages, terminal examples) is
captured on Linux by the screenshot script.

## Before you start

- Install the current bwf MSI.
- Keep your own connection safe: quit the tray ("Quit tray"), then rename
  `%LOCALAPPDATA%\bwf` to `%LOCALAPPDATA%\bwf-real` and
  `%APPDATA%\bwf` to `%APPDATA%\bwf-real` (the tray's settings: it
  remembers that the first backup was done, and `win-12` would not
  appear). Start "bwf" again
  from the Start menu: it is now a new, unconnected client. Afterwards,
  quit the tray, delete both `bwf` folders and rename both `bwf-real`
  back.
- Ask the server's owner for a connection code for a client named
  `Screenshot laptop` (it lasts 24 hours and starts `bwfdev1:`). On
  the server: `bwf client add "Screenshot laptop" --home-only`. The code is
  a secret until it is used: do not let it appear in a screenshot. After the screenshots
  the server's owner removes it: `bwf client revoke "Screenshot laptop"`.
- Put a 1 GB test file in Documents so that a backup runs long enough to
  show its progress (PowerShell):
  `$b = New-Object byte[] 1GB; (New-Object Random).NextBytes($b); [IO.File]::WriteAllBytes("$env:USERPROFILE\Documents\bwf-progress-test.bin", $b); Remove-Variable b`
  Delete it afterwards.
- Use light mode, 100 % display scaling if possible, and a browser window
  about 1280 pixels wide.
- Open menus close when a normal screenshot starts. Use the Snipping
  Tool (Win+Shift+S is not enough) with **"Snip in 5 seconds"**, then
  open the menu during the delay.
- Capture only the window or menu, not the whole screen. Your Windows
  user name appears in folder paths (`C:\Users\NAME\...`): either use an
  account with a neutral name, or list the files that show it, and they
  are blurred before publishing.
- Save as PNG with exactly the names below, in one folder.

## The list

| File | When | What must be visible |
|---|---|---|
| `win-01-start-menu.png` | after installing | the Start menu with "bwf" found by typing bwf |
| `win-02-tray-icon.png` | bwf started, not connected | the notification area with the bwf icon (show hidden icons if needed) |
| `win-03-tray-not-connected.png` | not connected | the tray menu open: "Not connected to a server yet" and "Connect to a server…" |
| `win-04-choose-password.png` | after "Connect to a server…" the first time | the browser page that asks you to choose a password (before typing one) |
| `win-05-enter-code.png` | after the password | the page that asks for the connection code, **empty** (take it before pasting) |
| `win-06-connecting.png` | right after pasting the code | the page that says it is connecting to the server, with the six words shown for information |
| `win-07-tray-connecting.png` | same moment | the tray menu with "Connecting to SERVER…" |
| `win-08-firewall.png` | the first start of `bwfd.exe` on this computer | Windows Firewall's "Do you want to allow public and private networks to access this app?" for `bwfd.exe` (only once per computer; then choose Cancel) |
| `win-09-folders.png` | once connected | the folder step with the suggested folders filled in |
| `win-10-web-home.png` | after confirming the folders | the client's home page in the browser |
| `win-11-tray-backing-up.png` | during the first backup | the tray menu with "Backing up: … of …" |
| `win-12-notification.png` | when the first backup finishes | the Windows notification |
| `win-13-tray-up-to-date.png` | after the backup | the whole tray menu: "Backups are up to date" and every item |
| `win-14-backup-settings.png` | "Open bwf", then Backup | the page with folders, exclusions, schedule and pause |
| `win-14b-backup-schedule.png` | the same page, scrolled down | the schedule and "Paused" (the page does not fit in one window) |
| `win-15-snapshots.png` | "Restore files…" | the list of backups by date |
| `win-16-browse.png` | open the newest backup | a folder inside it, with a file or folder ticked |
| `win-17-restore-form.png` | choose Restore | the restore form with the target folder |
| `win-18-restore-done.png` | after the restore | the finished restore page |
| `win-19-powershell.png` | any time after connecting | PowerShell with `bwf status` and `bwf doctor` |
| `win-20-tray-stopped.png` | after "Stop bwf" | the tray menu with "Start bwf" (then choose Start bwf again) |

## For a computer-use agent

Give the agent this section, the list above, and a connection code.

> You are taking screenshots of the bwf app on this Windows 11 PC for its
> user guides. Do not change anything except as described here.
>
> 1. Quit the bwf tray if it runs (right-click its icon in the
>    notification area, "Quit tray"). In File Explorer, rename the folders
>    `%LOCALAPPDATA%\bwf` and `%APPDATA%\bwf` to `bwf-real`. Do not delete
>    them.
> 2. Create the 1 GB test file with the PowerShell line in "Before you
>    start".
> 3. Take the screenshots in the order of the table, one PNG each, named
>    exactly as listed, saved in `%USERPROFILE%\Pictures\bwf-shots`. For
>    menus, use the Snipping Tool with a 5-second delay and open the menu
>    during the delay. Capture the window or menu only.
> 4. When asked for a password, choose a new one and write it down for the
>    user. Take `win-05` before entering the connection code, then paste the
>    code you were given. Never let the code appear in a screenshot. The
>    six words are shown for information only: there is nothing to
>    confirm.
> 5. Accept the suggested folders unchanged. For the restore, restore one
>    small file into a new folder `%USERPROFILE%\Desktop\bwf-restore-test`.
> 6. At the end: quit the tray, delete `%LOCALAPPDATA%\bwf` and `%APPDATA%\bwf`,
>    rename both `bwf-real` back to `bwf`, delete `bwf-progress-test.bin` and
>    `bwf-restore-test` (if Windows refuses with "Access is denied", first run
>    `icacls %USERPROFILE%\Desktop\bwf-restore-test /reset /T /Q`: the
>    restored `C\Users` keeps the permissions of `C:\Users`), and start
>    "bwf" from the Start menu. Check that
>    the tray shows the original server again.
> 7. Report the list of files taken, any that could not be taken and why,
>    and which ones show the Windows user name.

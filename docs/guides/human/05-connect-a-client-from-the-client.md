# 5. Connect a client: on the client

Your clients back up to your server; your server keeps a copy at a
friend's server.

This guide is for the laptop or desktop: **this computer**. You install
bwf, paste the connection code your server made, and check the folders
it suggests.

## What you need first

- A connection code from your server, a long string that starts with
  `bwfdev1:` ([4. Connect a client: on the
  server](04-connect-a-client-from-the-server.md)). It works once, for up
  to 24 hours.
- The bwf installer for this computer: an `.msi` for Windows, a `.pkg`
  for macOS, or the `.deb` or `.rpm` package for Linux.
- Your own account on this computer. bwf backs up **your** files, as you.

## Steps

### 1. Install bwf

**Windows.** Run `bwf-VERSION-windows-amd64-user.msi`. It installs for your
account only and needs no administrator rights. The installer is not
signed, so Windows SmartScreen warns: choose "More info", then "Run
anyway". When it is done, the installer starts bwf and your browser opens
its page: go on at step 3. (If no page opens, open **bwf** from the Start
menu and go on at step 2.)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The Windows Start menu with bwf found by typing bwf](../img/win-01-start-menu.png)

The bwf icon appears in the notification area (choose the small arrow to
show hidden icons if you do not see it):

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The notification area of Windows with the bwf icon](../img/win-02-tray-icon.png)

The first time bwf starts, Windows Firewall may ask whether to allow
`bwfd.exe` on public and private networks. Either answer works: bwf on a
laptop only makes connections out to its server, which the firewall lets
through. **Cancel** is the safer choice: bwf does not need the exception.

<!-- screenshot from docs/dev/screenshots-windows.md -->
![Windows Firewall asking whether to allow bwfd.exe on public and private networks, with Allow and Cancel](../img/win-08-firewall.png)

**macOS.** Open the `.pkg`. It is not signed, so macOS asks you to confirm
(System Settings, Privacy & Security, "Open Anyway"). It installs
`bwf.app` and starts the icon in the menu bar. When bwf first connects
to your server, macOS asks whether bwf may find devices on local
networks: choose **Allow**, or bwf cannot reach a server in your home.
The first backup asks for Desktop, Documents and Photos the same way
(user guide, [section 4.3](../../user-guide.md#43-macos)).

**A computer shared by several people.** The all-users installers
(`bwf-VERSION-windows-amd64-system.msi`, `bwf-VERSION-macos-system.pkg`)
back up every account's Documents, Desktop and Pictures as one client;
they need an administrator (user guide, [section
4.2.1](../../user-guide.md#421-windows-a-server-or-a-computer-shared-by-several-people)).
After you
choose bwf's password, it asks whether this computer is a server or a
client: choose **This computer is a client**. bwf then starts again as
a client; open it again from the tray (Open bwf) and go on at step 3.

**Linux.** Install the package (`sudo apt install ./bwf_VERSION_ARCH.deb`
or `sudo dnf install ./bwf-VERSION-1.ARCH.rpm`). Then, as yourself
(without `sudo`), start bwf now and at every login:

```sh
systemctl --user enable --now bwfd
```

Start the tray icon from your menu ("bwf"). On GNOME you need the
"AppIndicator and KStatusNotifierItem Support" extension to see it.

### 2. Choose "Connect to a server…" in the tray

Open the bwf icon's menu. It says **Not connected to a server yet**.
Choose **Connect to a server…**.

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The bwf tray menu on Windows: Not connected to a server yet, and Connect to a server…](../img/win-03-tray-not-connected.png)

Your browser opens this computer's own bwf page.

### 3. Choose a password

The first time, the page asks you to choose a password for bwf's pages on
this computer (at least 12 characters). No setup token is needed: you
opened it from the tray. You need this password to sign in later and to
confirm restores.

![A client's first page: Choose a password, with two password fields and the button Set the password](../img/17-client-first-run-password.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The same page in a browser on Windows](../img/win-04-choose-password.png)

### 4. Paste the connection code

The next page is **Connect this client to your server**. Paste the code
and choose **Continue**.

![The page Connect this client to your server: the field Connection code (a placeholder is shown here) and the button Continue](../img/18-client-enter-code.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The same page on Windows, before the code is pasted](../img/win-05-enter-code.png)

This computer joins your server at once. The page says it is connecting,
and shows **six words**. They are for information only: your server shows
the same words on this computer's page. There is nothing to confirm.

![The client connecting: Connecting to Server A, the six words of this link for information, and the button Cancel and start again](../img/19-client-connecting.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The connecting page on Windows](../img/win-06-connecting.png)

Meanwhile the tray says **Connecting to Server A** (with your server's
name):

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The bwf tray menu on Windows while it connects: Connecting to the server](../img/win-07-tray-connecting.png)

It usually connects within a minute.

Or in a terminal (from
[examples/07-client-connect-cli.txt](../examples/07-client-connect-cli.txt)):

```
$ bwf connect bwfdev1:EXAMPLE-CONNECTION-CODE@rendezvous.example.org
Server: Server A
This computer is called: Sam's laptop
Words: penguin fabric chicken gopher robot silver (the server shows the same on this computer's page)
This computer joined Server A and connects by itself within a minute or two. Check with: bwf connect status
Then choose the folders to back up: run bwf backup to see the suggested folders.
```

`bwf connect -` reads the code from what you paste instead (press Enter,
then Ctrl-D), so that it does not show in the list of running programs.
On Windows, the command is `bwf.exe` in a terminal opened after the
install.

### 5. Check the suggested folders

Once connected, the page asks which folders to back up. bwf suggests
them: on Windows, Documents, Desktop and Pictures; on macOS, the same
three in your home folder; on Linux, your home folder. Caches and the
trash are left out. Change the list if you like: **Browse the folders…**
lets you open folders and tick the ones to back up, each with its size,
and **Photos**, **Documents** and **Home folder** add those folders. Then
choose **Save and back up now**. **Nothing is backed up until you do.**

![The folders step: Choose the folders to back up, the suggested folder /home/alex, Skip caches and the trash ticked, and the button Save and back up now](../img/20-client-folders-suggested.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The folders step on Windows with the suggested folders filled in](../img/win-09-folders.png)

If you closed the page, the tray offers **Choose folders…**, which opens
this step again. On macOS, the first backup of Desktop, Documents and
Pictures makes the system ask for permission: allow it.

Or in a terminal: `bwf backup` shows the suggested folders, and
`bwf backup edit --suggested` saves them and starts the first backup. See
[7. Change backups on a client](07-edit-backups-on-a-client.md).

## What you should see

The client's home page shows your server, Connected, and the backups
(here after the first backups):

![The client's home page: Backed up to Server A, Connected, Idle with the last and next backup, the folders, Back up now, and what the server holds](../img/43-client-home-final.png)

<!-- screenshot from docs/dev/screenshots-windows.md -->
![The client's home page in the browser on Windows](../img/win-10-web-home.png)

Or in a terminal (from
[examples/06-client-first-start.txt](../examples/06-client-first-start.txt),
before folders were chosen):

```
$ bwf status
This client: bwf on my-computer.example.lan
  public key      RPDxim697YkyshMGpy+3TCntMdQpK3A6ZgVtFOpcQ2s=
  UDP port        41820
  software        bwf/0.0.0-dev

Server: Server A (connected at 192.168.1.10:41820)
  link             connected
  folders          
  schedule         every day, starting between 13:27 and 14:27
  state            idle
  next run         not planned
  last success     never
  on the server    0 snapshots, 0 B (as of 2026-12-09 13:31 CST)
  copy             Server B: waiting
warning: Choose the folders to back up: open bwf, or run bwf backup to see the suggested folders.
```

On Windows, the same commands work in PowerShell:

<!-- screenshot from docs/dev/screenshots-windows.md -->
![PowerShell on Windows with the output of bwf status and bwf doctor](../img/win-19-powershell.png)

On your server, the client is now on **Clients**, with a "New client"
notice ([guide 4, step 4](04-connect-a-client-from-the-server.md#4-check-the-joined-notice)).

## If something goes wrong

- **"this is an invite for pairing two servers, not a connection code.
  Enter it on a server (bwf accept), or ask your server for a connection
  code (Clients, Add a client)".** You pasted an invite (`bwf1:`). Ask
  your server for a connection code.
- **"this is not a connection code; it should start with bwfdev1:".**
  Copy the code again.
- **"this connection code is not valid; check that it was copied
  completely".** A piece is missing: copy all of it.
- **"connection code not found: it may have been used already, cancelled
  or expired, or a character is wrong; make a new one on the server"**, or
  **"this connection code has already been used, cancelled or has
  expired".** Make a new code on the server. If you did not use the code
  yourself, tell the server's owner: someone else may have.
- **It stays at "Connecting to SERVER".** Your server is off or cannot be
  reached. It connects when the server is back, until the code would have
  expired. To give up, choose **Cancel and start again** on the page (or
  `bwf connect --cancel`), then enter a new code.
- **"this computer is already connected to SERVER; to connect it to
  another server, run bwf connect --forget first".** It is already
  connected. Forgetting the server stops its backups until you connect
  again.
- **The tray says "bwfd is not running".** On Windows and macOS choose
  **Start bwf** in the tray. On Linux run `systemctl --user enable --now
  bwfd`. After **Stop bwf**, no backup runs until you choose **Start bwf**
  (or log in again):

  <!-- screenshot from docs/dev/screenshots-windows.md -->
  ![The bwf tray menu on Windows after Stop bwf, with Start bwf](../img/win-20-tray-stopped.png)
- **On Linux, `bwf-tray` prints "bwf-tray needs a desktop session (no
  D-Bus session bus)".** Start it from your desktop's menu, not from a text
  console or an SSH login.

`bwf doctor` checks everything and says what to do. The page
**Diagnostics** shows the same list:

![The client's Diagnostics page: its checklist, all OK, Connected to Server A](../img/44-client-diagnostics.png)

More in [docs/clients.md](../../clients.md#if-something-goes-wrong).

## Next

- [7. Change backups on a client](07-edit-backups-on-a-client.md)
- [8. Back up now](08-trigger-a-backup.md)

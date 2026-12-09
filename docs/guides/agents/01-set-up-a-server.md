# 01. Set up a server

**Purpose.** Take a freshly started server to the point where it can pair with
a friend: it answers, restic works, it has a name, a web admin password, and
(later, with the first backup set) a recovery sheet the human saved.

**Where it runs.** On the server.

- Docker: `docker exec bwf bwf ...`
- Package: `bwf ...` (account in the group `bwf`)
- Archive: `bwf --data DIR ...`

Installing and starting the server (`docker run ...`, `sudo systemctl enable
--now bwfd`) is in `docs/user-guide.md` sections 2 and 3. It needs choices
only the human can make (which folders the server may read, where restores
go, the time zone) and often `sudo`. Do it only when the human gave you
those choices.

**Do not use `bwf setup`.** It is an interview for a person at a terminal
(it asks questions on standard input and refuses without a terminal). Use
the individual commands below: `settings`, `set create`, `recovery`,
`invite`, `accept`.

## Preconditions: check first (read-only)

```
bwf status --json
bwf doctor --json
bwf web status --json
bwf recovery status --json
```

- `status --json`: `role` is `"box"` (it is `"device"` on a client: use
  tasks 05 and 07 there). `box.display_name`, `box.software`,
  `box.rendezvous`, `box.udp_port`, `restic.available` must be `true`.
- `doctor --json`: read `checks[]` (`id`, `status`, `message`, `fix`).
  `status` is `ok`, `todo`, `warn`, `fail` or `skip`. Exit 1 and
  `failed > 0` mean a `fail`. Do the `fix` text of a `fail` first, or report
  it. `todo` on `friends` is normal on a new server. `skip` means `bwfd` is
  not running.
- `web status --json`: `password_set` (false on a new server), `urls[]`,
  `cert_sha256`, `scheme`.
- `recovery status --json`: `initialized` (false until the first backup
  set), `confirmed`, `warning`.

No socket / "bwfd is not running": the server is not started. Docker: `docker ps
-a`, then `docker logs bwf` is **not** safe to read until the web password
exists (it holds the setup token): ask the human to look.

## Steps

### 1. Name the server (human chooses the name)

The friend sees this name. Ask the human what it should be.

```
bwf settings --display-name "Server A"
bwf settings
```

The second command prints the settings (no `--json`). It is safe to repeat.
Check `bwf status --json` `box.display_name`. A name that is not valid
gives: `this server's display name is not valid; set one with: bwf settings
--display-name NAME`.

### 2. Docker with bridge networking only: the LAN address

If the server runs with `-p` ports instead of `--network host`, your own
clients cannot find it until you give its LAN address. Ask the human for it.

```
bwf settings --local-endpoint 192.168.1.20:41820
```

(`--local-endpoint none` clears it.) Skip this step with `--network host`
or a package.

### 3. The web admin password (human only)

You do not choose it, and you do not read the setup token. Ask the human:

- Package, on the server: run `bwf web open`. A browser opens on a page where
  they only choose a password (at least 12 characters).
- Docker (no one-click link): the human runs `docker exec bwf bwf web
  token` in their own terminal, opens `https://SERVER-ADDRESS:8420/` (the
  `urls[]` of `web status --json`), compares the certificate fingerprint
  with `cert_sha256`, enters the token and chooses the password.

Then check `bwf web status --json`: `password_set` is `true`. If the
human gives you a password to set (`bwf web password` reads one line from
stdin), pipe it from the conversation once, and never store it:
`printf '%s\n' "$PW" | docker exec -i bwf bwf web password`. It signs every
web session out. Prefer that the human types it in the browser.

### 4. First backup set creates the recovery sheet

The household key is made when the first backup set is created (task 06).
**Do not run `recovery init` or `recovery show`**: they print the 42 words
to your output. After task 06 `recovery status --json` shows
`initialized: true`. Then tell the human, in these words or similar:

> Run `bwf recovery show` in your own terminal (Docker: `docker exec bwf bwf
> recovery show`), print the sheet, keep it away from your home and away
> from your friend. Then run `bwf recovery confirm` and type the four words
> it asks for.

Wait until `recovery status --json` has `confirmed: true`. Until then
`recovery.warning` in `bwf status --json` is non-empty.

### 5. Optional

- Alerts: `bwf settings --alert-webhook -` (URL on stdin),
  `--alert-smtp-host`, `--alert-smtp-password -` (stdin) and `--test-alert`.
  The addresses and the SMTP password are the human's.
- Let's Encrypt for the web UI: `bwf web acme NAME --accept-terms`: the
  human accepts the terms and owns the DNS name.

## Success criteria

- `bwf doctor --json` exits 0 and no check is `fail`.
- `box.display_name` is the chosen name. `restic.available` is true.
- `web status --json`: `password_set: true`.
- After task 06: `recovery status --json`: `initialized: true`, and
  (human-done) `confirmed: true`.

## Errors and what to do

| Message or exit | Meaning | Do |
|---|---|---|
| `bwf: bwfd is not running (no socket at ...)` (1) | server not started | report; the human starts it |
| `permission denied on ... your account may not use this bwfd` (1) | not in group `bwf` | the human runs `sudo usermod -aG bwf LOGIN`, logs in again |
| `restic is not available` / doctor `restic` fail | restic missing or older than 0.18.0 | follow the `fix` text; report |
| doctor `disk` fail | under 1 GB free | report; the human frees space |
| `bwfd does not understand this request ... different versions` (1) | `bwf` and `bwfd` versions differ | report both `bwf version` and `box.software` |
| usage text, exit 2 | a flag is wrong | read the first line, fix the flag |

## Idempotent or not

`settings` flags, `web status`, `doctor`, `status`: safe to repeat.
`web password` changes the password and signs everyone out. `recovery init`
is not for you.

## Human-in-the-loop

Display name, web password, recovery sheet (print, store, confirm),
`sudo`, bridge-network LAN address, mounting folders, alert addresses.

# Backup With Friends (bwf)

Two people who know each other each run an always-on computer (a "box": a
NAS, a Raspberry Pi, a home server). bwf connects the two boxes with an
encrypted tunnel and makes each box keep the other's backups. Your files
are encrypted on your own box before they leave it, so your friend stores
ciphertext only. A laptop can back up to its home box, and the box copies
those backups to your friends too.

bwf runs the backups for you (with [restic](https://restic.net/), which is
bundled), keeps them on your box, copies them to the friends you choose,
holds what you delete for a while on their side, and prints a recovery
sheet so that a lost box can be rebuilt from a friend's copy. It has no
accounts and no server that sees your data: a small public rendezvous
service only helps two boxes find each other, and you can run your own.

It is free software, MIT-licensed. Status: version 1 is in release
preparation; the installers are produced locally with `scripts/release.sh`. **No binaries
or images are published yet**: build the files you need (see
[docs/building.md](docs/building.md)).

## The parts

| Program | What it is |
|---|---|
| `bwfd` | the daemon: the tunnel, storage for friends, backups, the web UI. A **box** runs it as a service; a **laptop** runs it for one person |
| `bwf` | the command line, and the way to manage `bwfd` |
| `bwf-tray` | the system tray icon: status, "Back up now", "Open bwf" |
| `bwf-rendezvous` | the rendezvous service, for people who run their own |

`bwfd` and `bwf` are plain Go programs with no C code (`CGO_ENABLED=0`).

## Three ways to run a box

1. **Docker** (amd64 or arm64): one image, one volume at `/data`, restic
   inside, runs as a non-root user. Recommended with `--network host` on
   Linux. See [the user guide, section 2](docs/user-guide.md#2-a-box-with-docker).
2. **A `.deb` or `.rpm` package** (Debian, Ubuntu, Fedora and relatives):
   a systemd service under its own account `bwf`, data in `/var/lib/bwf`,
   and a group `bwf` whose members manage the box without `sudo`. See
   [the user guide, section 3](docs/user-guide.md#3-a-box-with-a-deb-or-rpm-package).
3. **By hand** from the static archive: unpack `bwfd` and `bwf`, install
   restic 0.18.0 or newer, and start `bwfd --mode box`. `bwfd --help` lists
   the settings.

## A laptop

A laptop runs `bwfd` in device mode, as the logged-in person, and backs up
that person's folders to the home box. Linux packages start it with a
systemd user service; on Windows and macOS the tray starts it. To add
one, run `bwf device add "Laptop A"` on the box and paste the code it
shows into the laptop's tray ("Connect to a box…") within 24 hours;
the laptop joins at once, and the box tells you that it did. See [the
user guide, section 4](docs/user-guide.md#4-a-laptop) and
[docs/laptops.md](docs/laptops.md).

## The first backup in short

```
docker load -i bwf-VERSION-linux-ARCH.docker.tar
docker run -d --name bwf --network host -v bwf-data:/data -v /srv/photos:/srv/photos:ro IMAGE
docker exec bwf bwf invite --quota 10G
```

then your friend runs `docker exec -i bwf bwf accept --quota 10G` and
pastes the invite; you compare six words by phone; and

```
docker exec bwf bwf set create --label Photos --source /srv/photos --to FRIEND
docker exec bwf bwf set run Photos
```

The [user guide](docs/user-guide.md) has every step, including the
recovery sheet and restoring, and what to do when something does not
connect.

## Documentation

- [docs/user-guide.md](docs/user-guide.md): install, pair, back up,
  restore, recover, troubleshoot.
- [docs/laptops.md](docs/laptops.md): laptops, the tray, lost laptops.
- [docs/self-hosting.md](docs/self-hosting.md): run your own rendezvous
  (binary or Docker).
- [docs/threat-model.md](docs/threat-model.md): who can do what, and what
  is not protected.
- [docs/protocol.md](docs/protocol.md): the pairing, tunnel and storage
  protocol, for audit or a compatible implementation.
- [docs/building.md](docs/building.md): reproducible builds, packages,
  signing.

The `.deb` and `.rpm` packages carry this file, the user guide and
`laptops.md` in `/usr/share/doc/bwf/`, and the archives carry this file;
the other documents above are in the source archive
(`bwf-VERSION-src.tar.gz`) and the repository.

Developer documents are in `docs/dev/` (`contracts.md` holds the design
decisions section by section; `testing.md` the test routine).

## Licence

MIT, see [LICENSE](LICENSE). Release files carry the licences of the
libraries inside them in `THIRD_PARTY_LICENSES.txt`, and restic's own
(BSD-2-Clause) where restic is bundled.

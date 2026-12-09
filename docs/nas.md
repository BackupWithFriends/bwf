# A bwf server on a NAS

This page puts the bwf server (the Docker image) on a NAS: Unraid,
TrueNAS SCALE and Synology DSM, or anything that runs Docker Compose. The
server is the same everywhere; only the place where you click differs. The
steps for each system were written from its documentation and have **not
been tried on a real Unraid, TrueNAS or Synology machine**. If a screen
differs, the commands and the settings below still say what the server
needs.

What the server needs, on any system:

- **The image.** No image is published: the release makes one file per
  architecture, `bwf-VERSION-linux-ARCH.docker.tar` (see
  [building](building.md)). Load it on the NAS; the name it gets is
  `localhost/bwf:VERSION` (a `+` in the version is written as `-`).
- **A volume at `/data`.** The server's state: its keys, its friends and
  the backups your friends send. Losing it loses the server.
- **Folders to back up**, mounted read-only wherever you like. The server
  sees only what you mount.
- **A folder at `/restore`**, writable by the container: restored files
  appear there. A restore into a folder of the container that is not
  mounted is refused, because those files would be lost when the
  container is recreated.
- **Network:** host networking if the NAS offers it. Otherwise publish
  **UDP 41820** (the tunnel) and **TCP 8420** (the web page, HTTPS), and
  tell your own clients the NAS's address:
  `bwf settings --local-endpoint NAS-ADDRESS:41820`.
- **The user.** The container runs as user 65532. The `/data` and `/restore`
  folders must be writable by it, and the folders to back up readable by
  it. If your shares belong to someone else, start the container as that
  user instead (`--user UID:GID`, `user:` in Compose); the numbers come
  from `id` on the NAS.
- **The time zone**, as `TZ`, for the schedules.

The files in the repository: [`deploy/compose/docker-compose.yml`](../deploy/compose/docker-compose.yml)
and [`deploy/unraid/bwf.xml`](../deploy/unraid/bwf.xml). The full list of
settings is in [the user guide, section 2](user-guide.md#2-a-server-with-docker).

## First start, on every system

The web page is at `https://NAS-ADDRESS:8420/`. Your browser warns about
the certificate: the server made its own, which is expected at home.
The first visit asks for a one-time **setup token**, printed once in the
container's log as the line "no admin password yet". Open the container's
log from the NAS's screen, or run:

```sh
docker logs bwf
docker exec bwf bwf web token      # prints it again
```

Then choose an admin password (at least 12 characters). The web page's
setup wizard goes on from there: [guide 1](guides/human/01-set-up-a-server.md).

## Docker Compose (any NAS with Docker)

```sh
docker load -i bwf-VERSION-linux-ARCH.docker.tar
sudo install -d -o 65532 -g 65532 -m 0755 /srv/bwf-restore
cd deploy/compose
BWF_IMAGE=localhost/bwf:VERSION docker compose up -d
```

Edit `docker-compose.yml` first: the time zone and one `volumes:` line per
folder to back up.

## Unraid

1. Open the Unraid terminal and load the image:
   `docker load -i /mnt/user/PATH/bwf-VERSION-linux-ARCH.docker.tar`.
2. Make the two folders and let the container's user write them. The
   template starts the container as `nobody` (99:100), which owns Unraid's
   shares:
   `mkdir -p /mnt/user/appdata/bwf /mnt/user/bwf-restore`, then
   `chown 99:100 /mnt/user/appdata/bwf /mnt/user/bwf-restore`.
3. Copy [`deploy/unraid/bwf.xml`](../deploy/unraid/bwf.xml) to
   `/boot/config/plugins/dockerMan/templates-user/bwf.xml`.
4. Docker, Add Container, Template **bwf**. Set **Repository** to the name
   `docker load` printed (the template says `localhost/bwf:VERSION`), your
   time zone, and one **Path** per share to back up, with Mode read-only.
   Network type **Host**. Apply.
5. Open the container's log (the icon at its row) for the setup token, and
   the WebUI entry of its menu for the page.

Appdata on a cache pool and the shares on the array both work: the server
reads the shares and writes only `/data` and `/restore`. Put `/data` on a
disk that is backed up if you can.

## TrueNAS SCALE

Versions with Docker-based apps (24.10 "Electric Eel" and later) can run
a Compose file as a custom app.

1. In a shell on the NAS, load the image:
   `docker load -i /mnt/POOL/PATH/bwf-VERSION-linux-ARCH.docker.tar`.
2. Make datasets for the server's state and for restored files, for
   example `POOL/apps/bwf` and `POOL/bwf-restore`, and give the
   container's user write access: in Datasets, Edit Permissions, user and
   group **65532** (or the user you will name in `user:` below), apply
   recursively.
3. Apps, Discover Apps, **Custom App** (the "Install via YAML" button).
   Paste the Compose file of [`deploy/compose/docker-compose.yml`](../deploy/compose/docker-compose.yml)
   with these changes: `image:` the loaded name, and the `volumes:` as
   host paths instead of the named volume:
   `/mnt/POOL/apps/bwf:/data`, `/mnt/POOL/bwf-restore:/restore`,
   `/mnt/POOL/photos:/srv/photos:ro`.
4. Install, then open the app's log (Workloads) for the setup token.

By default the TrueNAS web interface uses ports 80 and 443, not 8420 or 41820, so
host networking does not collide. If you cannot use host networking,
publish the two ports as in the Compose file. Older SCALE versions (Kubernetes
apps) use the form "Launch Docker Image": the same image, the same paths and
ports, host networking if you tick it.

## Synology DSM (Container Manager)

DSM 7.2 and later; Container Manager replaced the "Docker" package.

1. File Station: make `docker/bwf` and `docker/bwf-restore` (in the shared
   folder `docker`, which Container Manager makes), and a place to put the
   image file.
2. Container Manager, Image, Add, **Import from file**: choose
   `bwf-VERSION-linux-ARCH.docker.tar` (the Synology's architecture:
   `x86_64` is amd64; most others are arm64).
3. Project, Create. Name `bwf`, path `/docker/bwf`, source **Create
   docker-compose.yml**, and paste [`deploy/compose/docker-compose.yml`](../deploy/compose/docker-compose.yml)
   with these changes: `image:` the imported name; and the `volumes:` as
   `/volume1/docker/bwf:/data`, `/volume1/docker/bwf-restore:/restore`,
   `/volume1/photo:/srv/photos:ro` (your own shares).
4. Permissions: the container's user must write the first two folders and
   read the shares. Find the numbers of an administrator account with
   `id` in an SSH session, and add to the service in the Compose file:
   `user: "UID:GID"`. A share that only some users may read needs a user
   that may read it. DSM's ACLs can make a folder look readable in File
   Station and not be readable to a container: if the log says "permission
   denied", set the user.
5. Build the project. The setup token is in the project's log (Project,
   `bwf`, Log).

By default DSM's own web interface uses ports 5000 and 5001, so 8420 and 41820 are
free. If you turn on the Synology firewall, allow UDP 41820 and allow
TCP 8420 from your home network only; never forward TCP 8420 from the
internet (see [the user guide, section 3.5](user-guide.md#35-firewall)).

## After it runs

- Check: `docker exec bwf bwf status`.
- Give the server a name your friend will recognise, make an invite or
  accept one, and add the first backup set: [guides 2 and
  3](guides/human/02-send-an-invite.md) and [the user guide, section
  5](user-guide.md).
- Every `bwf` command is run as `docker exec bwf bwf ...`.
- A restore goes to `/restore`, which you mounted: look in the folder you
  chose. Restoring into a folder that is not mounted into the container is
  refused (`--force` overrides it, and the files are then lost when the
  container is recreated).

# Running BeClip

BeClip runs as one container behind a reverse proxy that terminates TLS.
The container listens on plain HTTP; the proxy must reach it, and the
public must not.

## 1. Set up the folder

Use either the published image or a checkout of the repository:

- **The published image:** make an empty folder and download the compose
  file of the version you run into it. The newest version is on
  https://github.com/cderici/beclip/releases. Below, replace 0.1.0 with its
  number, without the leading "v".

  ```sh
  curl -fsSLO https://raw.githubusercontent.com/cderici/beclip/v0.1.0/deploy/compose.yaml
  ```

  In `.env` below, set `BECLIP_IMAGE`.

- **A checkout:** work in its `deploy/` folder. Compose builds the image
  from the checkout.

Then, in that folder:

```sh
# The master key: 32 random bytes, base64, readable only by the container
# user (uid 65532). Keep a copy somewhere safe: without it, a backup is
# useless.
openssl rand -base64 32 | sudo install -o 65532 -g 65532 -m 400 /dev/stdin beclip_key

# The data folder, owned by the container user.
sudo install -d -o 65532 -g 65532 -m 700 data
```

Create `.env` next to `compose.yaml`:

```sh
# The published image; leave this out to build the image from a checkout.
# BECLIP_IMAGE=ghcr.io/cderici/beclip:0.1.0
BECLIP_PUBLIC_URL=https://clip.example.com
# The address your proxy connects from, as CIDRs (comma-separated).
BECLIP_TRUSTED_PROXIES=192.0.2.1/32
# Optional:
# BECLIP_BIND=192.0.2.10          # publish the port on one address (default 0.0.0.0: all IPv4 addresses)
# BECLIP_PORT=8080
# BECLIP_BACKUP_RECIPIENT=age1...
# BECLIP_RETENTION_ITEMS=500
# BECLIP_RETENTION_DAYS=30
# BECLIP_SENSITIVE_TTL=15m
# BECLIP_MAX_TEXT_BYTES=1048576
# BECLIP_MAX_FILE_BYTES=20971520  # images and files, at most 268435456; raise the proxy's body limit with it
```

`BECLIP_PUBLIC_URL` must be the address people type in the browser. It
must be `https`, with a domain name (passkeys don't work with an IP
address). `http://localhost` is allowed for testing.

For `BECLIP_TRUSTED_PROXIES`, use the address BeClip sees for the proxy:
the `"ip"` field of its request log shows it. A proxy on another host
usually appears with that host's address. A proxy on the same host,
connecting to the published port, may appear as a Docker network gateway
address instead of 127.0.0.1.

## 2. Start it

```sh
docker compose up -d --no-build   # the published image
docker compose up -d --build      # from a checkout
docker compose logs -f
```

With the published image, `--no-build` makes a failed download stop with
an error instead of trying to build an image.

`GET /healthz` answers while the process runs; `GET /readyz` answers once
the database works. Both answer over plain HTTP from any address.

## 3. Put the proxy in front

Examples: [traefik/beclip.yml](traefik/beclip.yml),
[caddy/Caddyfile](caddy/Caddyfile), [nginx/beclip.conf](nginx/beclip.conf).
Whatever the proxy, it must:

- set `X-Forwarded-For` and `X-Forwarded-Proto` itself;
- connect from an address listed in `BECLIP_TRUSTED_PROXIES`;
- not buffer `GET /api/events` (a long-lived event stream with a heartbeat
  every 25 seconds);
- accept request bodies a little larger than both `BECLIP_MAX_TEXT_BYTES`
  and `BECLIP_MAX_FILE_BYTES` (which is 20 MiB by default); a file upload
  adds a few hundred bytes of framing;
- give uploads time: Traefik v3 cuts a request whose body takes longer
  than the entrypoint's `respondingTimeouts.readTimeout` (60 seconds by
  default), so a 20 MiB upload then needs about 2.8 Mbit/s. Raise it there
  if uploads come over slow links.

Requests that reach BeClip directly over plain HTTP, not through the
proxy, get `421 Misdirected Request`.

## 4. Register the first passkey

```sh
docker compose exec beclip /beclip admin enroll --name yourname
```

It prints a link that works once, for 15 minutes. Open it on your device
and register a passkey. To add more devices later, use "Add device" on a
signed-in device, or run `admin enroll` again.

## Lost device

```sh
docker compose exec beclip /beclip admin passkey list
docker compose exec beclip /beclip admin passkey delete 3f2a9c   # an ID prefix is enough
docker compose exec beclip /beclip admin sessions revoke         # signs out every device
```

Deleting a passkey also ends its sessions. Open event streams of revoked
sessions close within 25 seconds.

## Backups

Backups are off by default: clipboard history is mostly short-lived and
often holds secrets. To take one, create an age key pair once and keep the
identity file off this host:

```sh
age-keygen -o beclip-backup.key     # prints the recipient: age1...
```

`--recipient` (or `BECLIP_BACKUP_RECIPIENT`) takes an age recipient:
`age1...` or a post-quantum `age1pq1...`. SSH keys and age plugins are not
supported.

A backup is a consistent snapshot, taken while BeClip runs, and only `age`
can read it. `admin backup` never overwrites a file, so give each backup a
new name. The target must be on a filesystem with hard links (the backup
appears in one atomic step), for example under `/data`:

```sh
f=backup-$(date +%F-%H%M).age
docker compose exec -T beclip /beclip admin backup --recipient age1... /data/$f
sudo mv data/$f /somewhere/safe/   # data/ belongs to uid 65532
```

In a crontab, `cd` into this folder first and write `%` as `\%`.

If the process is killed hard (SIGKILL) during a backup, a plaintext
snapshot `data/.backup-*.db` (mode 0600) can stay behind; delete it.

To restore, decrypt the backup where the identity file lives and copy
`beclip.db` to this host:

```sh
(umask 077; age -d -i beclip-backup.key backup-2026-11-24-0300.age > beclip.db)
```

Then, in this folder:

```sh
docker compose stop
sudo rm -f data/beclip.db data/beclip.db-wal data/beclip.db-shm
sudo install -o 65532 -g 65532 -m 600 beclip.db data/beclip.db
rm beclip.db
docker compose up -d
```

Use the same `beclip_key` as before: the items inside the database stay
encrypted with it.

## Updating

Take a backup first (see Backups): a new version may upgrade the
database, and an older version then refuses to start with it.

With the published image, download the new version's `compose.yaml` as in
step 1, change the version in `BECLIP_IMAGE`, and run
`docker compose up -d --no-build`. From a checkout, check out the new
version's tag and run `docker compose up -d --build`.

## Without Docker

Each release on https://github.com/cderici/beclip/releases also has a
static Linux binary, in `beclip_<version>_linux_amd64.tar.gz` and
`beclip_<version>_linux_arm64.tar.gz`. Check the download against
`beclip_<version>_checksums.txt`:

```sh
sha256sum --check --ignore-missing beclip_0.1.0_checksums.txt
```

Run it as an unprivileged user of its own, with the settings above as
environment variables, except `BECLIP_IMAGE`, `BECLIP_BIND` and
`BECLIP_PORT`, which only compose reads. Two settings must be set to real
paths, because their defaults are the container's:

- `BECLIP_DATA_DIR`: a folder only that user can read (mode 700);
- `BECLIP_KEY_FILE`: the key file, made as in step 1 but owned by that
  user, outside the data folder.

`BECLIP_LISTEN` sets the address BeClip listens on (default `:8080`, all
addresses). With the proxy on the same host, use `127.0.0.1:8080`. Start
it with `beclip serve`, and run the `admin` commands as the same user with
the same environment. Step 3 applies unchanged.

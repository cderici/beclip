# Running BeClip

BeClip runs as one container behind a reverse proxy that terminates TLS.
The container listens on plain HTTP; the proxy must reach it, and the
public must not.

## 1. Set up the folder

Run these in this `deploy/` folder of a checkout of the repository: the
compose file builds the image from the checkout.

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
docker compose up -d --build
docker compose logs -f
```

`GET /healthz` answers while the process runs; `GET /readyz` answers once
the database works. Both answer over plain HTTP from any address.

## 3. Put the proxy in front

Examples: `traefik/beclip.yml`, `caddy/Caddyfile`, `nginx/beclip.conf`.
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

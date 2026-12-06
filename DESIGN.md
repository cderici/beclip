# BeClip — Design

BeClip is a self-hosted, browser-first clipboard that works across devices. You open one web page from any device or OS and see your clipboard history: pinned items on top, then the rest newest first. Each item has a **Copy** button that puts it on that device's local clipboard.

The name: beryllium oxide conducts heat almost as well as a metal while staying an electrical insulator. BeClip aims to do the same with your clipboard: move it fast, keep it sealed.

Status: design agreed 2026-11-23. M1 is implemented.

## Goals

- Any modern browser on any OS can see the history and copy an item with one click.
- Adding items is fast everywhere: paste on the page, drag and drop, the Android share sheet, an iOS Shortcut, or the CLI.
- Safe to expose on the internet: strong auth, nothing sensitive in logs, short-lived secrets.
- Trivial to self-host: one binary, one SQLite file, one container, configured only through environment variables.
- Open source, documented, with a written threat model.

## Non-goals (v1)

- Automatic background clipboard sync. Browsers cannot read the OS clipboard in the background. Native agents may come later.
- End-to-end encryption. Deferred (see Security).
- Multi-user. The schema is multi-user ready, but v1 runs as a single user and registration closes after the first account.
- High availability or clustering.

## Architecture

```
browser (PWA) ──HTTPS──▶ reverse proxy (TLS) ──HTTP──▶ beclip serve ──▶ SQLite (WAL)
CLI / iOS Shortcut ──HTTPS + Bearer token──┘
```

A single Go binary, `beclip`:

```
beclip serve                          # HTTP server + embedded web UI
beclip push [text] | < stdin          # add an item (CLI client)
beclip pull                           # print the newest item
beclip admin enroll [--name NAME]     # one-time link to register a passkey (bootstrap / recovery)
beclip admin token create --scope push|read|full [--name phone]
beclip admin passkey list | delete <id>   # lost device: remove a passkey and its sessions
beclip admin sessions revoke          # sign out every device
beclip admin backup [--recipient age1...] <file>   # consistent snapshot (VACUUM INTO), encrypted with age
```

### Stack

- Go stdlib `net/http`, `modernc.org/sqlite` (pure Go, so there's no cgo and cross-compiling stays simple), `go-webauthn/webauthn`.
- Frontend: vanilla TypeScript bundled with esbuild and embedded via `embed.FS`. No framework.
- Releases: goreleaser builds a multi-arch distroless image on GHCR with pinned semver tags, plus CLI binaries for Linux, macOS and Windows.

## Data model

| table       | key fields |
|-------------|-----------|
| `users`     | id, name, created_at, webauthn_handle |
| `passkeys`  | id, user_id, credential (webauthn), label, created_at, last_used_at |
| `sessions`  | id (hashed), user_id, passkey_id, created_at, expires_at, user_agent |
| `enrollments` | id (hashed), user_id (or user_name and webauthn_handle for the first user), created_at, expires_at, used_at |
| `api_tokens`| id, user_id, name, scope, hash, created_at, last_used_at (M2) |
| `items`     | id (ULID), user_id, kind (text/image/file), mime, size, content_mac, content (encrypted), source, created_at, pinned, sensitive, expires_at |
| `audit_log` | ts, user_id, event, ip |

- **Encryption at rest:** each item is encrypted with AES-256-GCM using a key read from `BECLIP_KEY_FILE`, which lives outside the data directory. This protects against a leaked disk or backup. It does not protect against root on the host.
- **Dedup:** re-adding content whose `content_mac` (an HMAC-SHA256 with a key derived from the key file, so a leaked database can't be checked against guesses of the content) already exists bumps the existing item to the top.
- **Retention:** keep the last N items (default 500) or 30 days, whichever comes first. Pinned items are exempt. Sensitive items expire after 15 minutes by default, even when pinned.
- **Limits:** 1 MB per text item, 20 MB per image or file. Both are configurable.

## HTTP API

```
GET    /api/items?before=<cursor>&limit=50&q=<text>   pinned first, then newest first; cursor pagination, optional search
POST   /api/items                        text/plain body, or multipart (image/file)
GET    /api/items/{id}/raw
PATCH  /api/items/{id}                   {pinned, sensitive}
DELETE /api/items/{id}
DELETE /api/items                        clear all unpinned
GET    /api/events                       SSE: item.created / item.updated / item.deleted (ids)
POST   /share                            Web Share Target (PWA, Android)
POST   /api/enrollments                  one-time link for a new device
POST   /auth/webauthn/{register,login}/{begin,finish}
POST   /auth/logout
GET    /healthz   /readyz
```

The list puts pinned items first, so `beclip pull` (M2, "the newest item") needs a newest-first listing, which the API does not offer yet.

## Auth

- **Browser:** passkeys (WebAuthn). A successful login sets a session cookie: `HttpOnly; Secure; SameSite=Strict`.
- **CLI and Shortcuts:** Bearer API tokens with scopes `push`, `read` or `full`. Only the hash is stored. A push-only token is safe to keep on a phone.
- **Bootstrap and recovery:** `beclip admin enroll` prints a one-time link with a 15-minute TTL. A device that is already logged in can generate the same link for a new device.

## Frontend

- Pinned items in their own section on top, then the rest newest first, growing downward with infinite scroll. Each item has **Copy**, pin, delete and a sensitive toggle, plus there's a search box.
- **Adding:** a paste anywhere on the page adds an item, drag-and-drop adds images and files, and a text box covers mobile.
- **Copy rules (iOS Safari is strict about user gestures):**
  - Text up to 64 KB is inlined in the list response, so `navigator.clipboard.writeText()` runs synchronously inside the click.
  - Larger text and images use `new ClipboardItem({type: fetchPromise})`. Safari accepts a promise here.
  - Images are copied as `image/png`, the only image type that browsers write reliably. Other file kinds are downloaded, not copied.
- Live updates arrive over SSE, so every open tab sees new items instantly. The header shows whether the stream is live.
- **Look:** dark only: deep navy panels with orange marks and cyan light; long items are clamped behind "Show more", sensitive items are blurred until tapped. The fonts (Inter, Geist, JetBrains Mono, under the SIL Open Font License) are served by BeClip itself.
- A web app manifest with icons makes BeClip installable from the browser's menu (Chrome needs no service worker for that; its automatic install prompt does, and BeClip does nothing offline anyway). In M2 the manifest gains `share_target`, so Android can share text and images straight into BeClip. On iOS, a documented Shortcut POSTs with a push token.

## Security

- **Proxy trust:** `BECLIP_TRUSTED_PROXIES` (a CIDR list). `X-Forwarded-For` and `X-Forwarded-Proto` are honored only from these addresses.
- **WebAuthn:** the RP ID and origin are derived from `BECLIP_PUBLIC_URL`.
- **CSP:** strict, with `default-src 'self'` and no inline script.
- **Requests that change data:** require a matching `Origin` header plus a SameSite=Strict cookie, or a Bearer token.
- **Rate limits:** on auth endpoints and on pushes.
- **Logging:** item contents are never logged.
- **End-to-end encryption (later):** web-delivered crypto can't protect against the server that serves the JavaScript, so it only makes sense alongside native or extension clients. It is deferred.
- `SECURITY.md` and `docs/threat-model.md` ship before the first public release.

## Configuration

```
BECLIP_PUBLIC_URL=https://clip.example.com   # required
BECLIP_LISTEN=:8080
BECLIP_DATA_DIR=/data
BECLIP_KEY_FILE=/run/secrets/beclip_key
BECLIP_TRUSTED_PROXIES=10.0.0.0/8
BECLIP_RETENTION_ITEMS=500
BECLIP_RETENTION_DAYS=30
BECLIP_SENSITIVE_TTL=15m
BECLIP_MAX_TEXT_BYTES=1048576
BECLIP_BACKUP_RECIPIENT=age1...              # optional, for admin backup
```

## Deployment

- **Reference deployment:** Docker Compose with a `./data` volume and a key file as a Docker secret, behind any TLS-terminating proxy (Traefik, Caddy or nginx examples in `deploy/`).
- **Backups:** off by default. Clipboard history is mostly ephemeral and often contains secrets. `beclip admin backup` gives operators a consistent encrypted snapshot to schedule wherever they like.
- **Kubernetes:** a Helm chart is a later nice-to-have. The app is a single replica because it uses SQLite.

## Milestones

1. **M1 (usable daily):** text items, passkeys, list and copy, paste-to-add, SSE, retention, `admin enroll`, `admin backup`, compose deployment.
2. **M2:** images and files, PWA share target, CLI with tokens, iOS Shortcut docs.
3. **M3 (public release):** README with screenshots, threat model, SECURITY.md, goreleaser + GHCR, CI.
4. **Later:** E2E encryption, multi-user, native sync agents, browser extension, Helm chart.

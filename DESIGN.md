# BeClip — Design

BeClip is a self-hosted, browser-first clipboard that works across devices. You open one web page from any device or OS and see your clipboard history: pinned items on top, then the rest newest first. Each item has a **Copy** button that puts it on that device's local clipboard.

The name: beryllium oxide conducts heat almost as well as a metal while staying an electrical insulator. BeClip aims to do the same with your clipboard: move it fast, keep it sealed.

Status: design agreed 2026-11-23. M1 and M2 are implemented; M3 adds the public release.

## Goals

- Any modern browser on any OS can see the history and copy an item with one click.
- Adding items is fast everywhere: paste on the page, drag and drop, or the Android share sheet.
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
```

A single Go binary, `beclip`:

```
beclip serve                          # HTTP server + embedded web UI
beclip admin enroll [--name NAME]     # one-time link to register a passkey (bootstrap / recovery)
beclip admin passkey list | delete <id>   # lost device: remove a passkey and its sessions
beclip admin sessions revoke          # sign out every device
beclip admin backup [--recipient age1...] <file>   # consistent snapshot (VACUUM INTO), encrypted with age
```

### Stack

- Go stdlib `net/http`, `modernc.org/sqlite` (pure Go, so there's no cgo and cross-compiling stays simple), `go-webauthn/webauthn`.
- Frontend: vanilla TypeScript bundled with esbuild and embedded via `embed.FS`. No framework.
- Releases: for each version tag, goreleaser publishes Linux binaries (amd64 and arm64) and a multi-arch distroless image on GHCR, tagged with the version only. CI runs every test on each push to a branch and each pull request, and builds a snapshot of the release.

## Data model

| table       | key fields |
|-------------|-----------|
| `users`     | id, name, created_at, webauthn_handle |
| `passkeys`  | id, user_id, credential (webauthn), label, created_at, last_used_at |
| `sessions`  | id (hashed), user_id, passkey_id, created_at, expires_at, user_agent |
| `enrollments` | id (hashed), user_id (or user_name and webauthn_handle for the first user), created_at, expires_at, used_at |
| `items`     | id (ULID), user_id, kind (text/image/file), mime, size, content_mac, content (encrypted text; empty for images and files), source, created_at, pinned, sensitive, expires_at, name (encrypted file name), note (encrypted; NULL when none) |
| `item_files`| item_id, content (encrypted bytes of an image or file) |
| `audit_log` | ts, user_id, event, ip |

- **Encryption at rest:** each item is encrypted with AES-256-GCM using a key read from `BECLIP_KEY_FILE`, which lives outside the data directory. This protects against a leaked disk or backup. It does not protect against root on the host.
- **Dedup:** re-adding content whose `content_mac` (an HMAC-SHA256 with a key derived from the key file, so a leaked database can't be checked against guesses of the content) already exists bumps the existing item to the top. It keeps its pin and its sensitive mark, and its note unless it is added with a new one.
- **Retention:** keep the last N items (default 500) or 30 days, whichever comes first. Pinned items are exempt. Sensitive items expire after 15 minutes by default, even when pinned.
- **Limits:** 1 MB per text item, 20 MB per image or file. Both are configurable.
- **Images and files:** an image is png, jpeg, gif or webp, confirmed by its first bytes; anything else is a file. Their bytes live in `item_files`, apart from `items`, so listing and search never read them; only the raw download does.

## HTTP API

```
GET    /api/items?before=<cursor>&limit=50&q=<text>   pinned first, then newest first; cursor pagination, optional search of texts, file names and notes
POST   /api/items                        text/plain body, or multipart/form-data with one part "file"; an optional X-Note header holds a note, as base64 of its UTF-8 text
GET    /api/items/{id}/raw               text and images inline, files as attachments under their name
PATCH  /api/items/{id}                   {pinned, sensitive, note}; an empty note removes it
DELETE /api/items/{id}
DELETE /api/items                        clear all unpinned
GET    /api/events                       SSE: item.created / item.updated / item.deleted (ids)
POST   /share                            Web Share Target (Android): the service worker answers it; the server only redirects when no worker is active
GET    /sw.js                            the service worker
POST   /api/enrollments                  one-time link for a new device
POST   /auth/webauthn/{register,login}/{begin,finish}
POST   /auth/logout
GET    /healthz   /readyz
```

## Auth

- **Browser:** passkeys (WebAuthn). A successful login sets a session cookie: `HttpOnly; Secure; SameSite=Strict`.
- **Bootstrap and recovery:** `beclip admin enroll` prints a one-time link with a 15-minute TTL. A device that is already logged in can generate the same link for a new device.

## Frontend

- Pinned items in their own section on top, then the rest newest first, growing downward with infinite scroll. Each item has **Copy**, pin, note, delete and a sensitive toggle.
- **Search:** a button in the header opens the search field, so the add box is the only box on the page. The button, or Escape in the field, closes it and shows the whole list again. The button is orange while the field is open, and stays orange when the whole list could not be loaded and the matches are still shown.
- **Adding:** a paste anywhere on the page adds an item (its text when the clipboard has text, otherwise its images and files), drag-and-drop adds images and files, and a text box covers mobile (images and files pasted into it are uploaded). The box has a field for a note. The note goes with the text in the box; while the box is empty, it goes with what is pasted or dropped, on each file when there are several. A failed add puts the text and the note back if the box is still empty; for a paste or a drop only the note comes back, and for files only if none was added.
- **Cards:** images show inline; files show their name and type with a **Download** button instead of **Copy**; links in text open in a new tab. Where the browser has a share sheet (Chrome on Android, Windows and macOS; not Linux), each card has a **Share** button: text up to 120 KiB as text, longer text as a .txt file, images and files as files. Chrome shares only images, audio, video, PDF and text-like files, so other types say so before anything is downloaded.
- **Copy rules (iOS Safari is strict about user gestures):**
  - Text up to 64 KB is inlined in the list response, so `navigator.clipboard.writeText()` runs synchronously inside the click.
  - Larger text and images use `new ClipboardItem({type: fetchPromise})`. Safari accepts a promise here.
  - Images are copied as `image/png`, the only image type that browsers write reliably; other image types are converted in the browser first. Other file kinds are downloaded, not copied.
- **Notes:** a note can be typed while adding an item. Later, the note button opens a one-line editor on the card. The note shows under the card's top line on every device, and search matches it. An open editor keeps its text and focus through live updates of its card.
- Live updates arrive over SSE, so every open tab sees new items instantly. The header shows whether the stream is live.
- **Look:** dark only: deep navy panels with orange marks and cyan light; long items are clamped behind "Show more", links stay on one line and scroll sideways, sensitive items are blurred until tapped, but their note stays readable. The fonts (Inter, Geist, JetBrains Mono, under the SIL Open Font License) are served by BeClip itself.
- A web app manifest with icons makes BeClip installable from the browser's menu (Chrome needs no service worker for that; its automatic install prompt does, and BeClip does nothing offline anyway).
- **Sharing from Android:** the manifest's `share_target` puts BeClip in the share sheet for text, links, images and any file. A service worker scoped to `/share` keeps each share in Cache Storage and sends the app to its page. Any website can post to `/share` too, so the page first shows what arrived and when, and asks "Add this shared item?", with a field for a note that goes on every part of the share. The page uploads the share with the user's session, so Android's request needs no cookie. It uploads only after Add. Discard deletes the share. The worker controls no page and caches nothing else. A share made while signed out waits and is asked about after sign-in. When an upload is interrupted, the share's remaining parts are asked about again on the next start, with the note. Only an item the server refuses is dropped, with a message.

## Security

- **Proxy trust:** `BECLIP_TRUSTED_PROXIES` (a CIDR list). `X-Forwarded-For` and `X-Forwarded-Proto` are honored only from these addresses.
- **WebAuthn:** the RP ID and origin are derived from `BECLIP_PUBLIC_URL`.
- **CSP:** strict, with `default-src 'self'` and no inline script.
- **Requests that change data:** require a matching `Origin` header plus a SameSite=Strict cookie.
- **Rate limits:** on auth endpoints and on adding items.
- **Logging:** item contents and notes are never logged.
- **End-to-end encryption (later):** web-delivered crypto can't protect against the server that serves the JavaScript, so it only makes sense alongside native or extension clients. It is deferred.
- `SECURITY.md` says how to report a vulnerability; `docs/threat-model.md` says what BeClip protects and what it doesn't.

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
BECLIP_MAX_FILE_BYTES=20971520
BECLIP_BACKUP_RECIPIENT=age1...              # optional, for admin backup
```

## Deployment

- **Reference deployment:** Docker Compose, with the published image or one built from a checkout, a `./data` volume and a key file as a Docker secret, behind any TLS-terminating proxy (Traefik, Caddy or nginx examples in `deploy/`).
- **Backups:** off by default. Clipboard history is mostly ephemeral and often contains secrets. `beclip admin backup` gives operators a consistent encrypted snapshot to schedule wherever they like.
- **Kubernetes:** a Helm chart is a later nice-to-have. The app is a single replica because it uses SQLite.

## Milestones

1. **M1 (usable daily):** text items, passkeys, list and copy, paste-to-add, SSE, retention, `admin enroll`, `admin backup`, compose deployment.
2. **M2:** images and files, the Android share target.
3. **M3 (public release):** README with screenshots, threat model, SECURITY.md, goreleaser + GHCR, CI.
4. **Later:** E2E encryption, multi-user, native sync agents, browser extension, Helm chart.

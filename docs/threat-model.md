# Threat model

BeClip keeps one person's clipboard history on a server they run, and
shows it in the browser on their devices. This page says what BeClip
protects, against whom, and what it doesn't protect.

## What is at stake

- Item contents: text, images, files, file names and notes.
- Access: the passkeys, and the sessions of signed-in devices.
- The key file, which encrypts the items, and the backups.

## Where it runs

```
browser ──HTTPS──▶ reverse proxy (TLS) ──HTTP──▶ BeClip ──▶ SQLite file in the data folder
                                                   │
                                                   └──▶ key file, outside the data folder
```

The proxy and BeClip are trusted: both see items in plaintext. The data
folder is trusted less: the items in it are encrypted, as long as the key
file is kept apart from it and from its backups.

## Protections

- **Network:** TLS ends at the proxy. With an `https` public address,
  BeClip answers only requests that a proxy listed in
  `BECLIP_TRUSTED_PROXIES` forwarded with `X-Forwarded-Proto: https`.
  Every other request gets `421 Misdirected Request`, except `/healthz`
  and `/readyz`. BeClip ignores the forwarding headers of clients outside
  the list.
- **Sign-in:** there are passkeys only, no passwords. A one-time link
  registers a passkey. `beclip admin enroll` makes one, and so does "Add
  device" on a signed-in device. The link works once, for 15 minutes.
- **Cloned passkeys:** a sign-in is refused and logged when the passkey's
  signature counter didn't go up, which is a sign of a cloned passkey.
  Passkeys that always report 0, such as synced ones, can't be checked
  this way.
- **Sessions:** a session is a random token in a cookie that is
  `HttpOnly`, `Secure` and `SameSite=Strict`. It is valid for 30 days. The
  database stores only the SHA-256 of session tokens and of enrollment
  links. Signing out, `admin passkey delete` and `admin sessions revoke`
  end sessions. Their open live-update streams close within 25 seconds.
- **Cross-site requests:** every request that changes data needs a
  matching `Origin` header, besides the `SameSite` cookie. The one
  exception is `POST /share`, the share target. The page's service worker
  keeps what arrives there, and the page adds it only after you tap Add
  (see "Shares from websites" below).
- **The page:** a strict Content Security Policy allows no inline scripts
  and nothing from other origins.
- **Rate limits:** passkey sign-in and registration requests are limited
  to 10 per minute per client IP. IPv6 clients share one limit per /64
  network. New items are limited to 120 per minute per user.
- **At rest:** item contents, file names and notes are encrypted with
  AES-256-GCM, under a key derived from the key file. Duplicates are found
  by an HMAC of the content under another derived key, so the database
  alone can't be checked against guesses of an item.
- **Logs:** BeClip's request log records the method, the route pattern,
  the status, the duration and the client IP. It never records item
  contents, notes or search text.
- **Sensitive items:** they are blurred until tapped; their note stays
  readable. They are deleted 15 minutes (`BECLIP_SENSITIVE_TTL`) after
  being marked, even when pinned.
- **Backups:** they are off by default. `beclip admin backup` writes a
  snapshot that only the holder of an age identity can read.
- **Audit log:** it records enrollment links made and used, passkeys
  added and deleted, sign-ins and failed sign-ins, clone warnings,
  sign-outs and session revocations. Each entry has the client IP, or
  "local" for admin commands. Entries are kept for 90 days.

## What BeClip doesn't protect against

- **The server's administrators.** Anyone with root or docker-group access
  on the host can read every item. So can anyone with both the key file
  and the database.
- **The proxy and BeClip themselves.** Both see items in plaintext. There
  is no end-to-end encryption. A compromised server can also serve a page
  that leaks what you add or copy.
- **The link between the proxy and BeClip.** It is plain HTTP. Anyone who
  can watch it sees items and session cookies. Keep the proxy on the same
  host, or on a private network you trust.
- **Shares from websites.** Once you have used BeClip in a browser, any
  web page you open in that browser can send BeClip a share, the way an
  app does. BeClip shows each share and asks "Add this shared item?"
  before it adds anything. A share from a website can wait and show up
  later, before one of your own. The question says when the share
  arrived. Tap Discard on any share you don't recognize.
- **Metadata.** The database keeps these in clear:
  - each item's kind, type, size, times, and pinned and sensitive flags;
  - the user name;
  - each passkey's label (the device name) and when it was created and
    last used;
  - each session's browser user agent and creation time;
  - the whole audit log.
- **The proxy's access log.** Search text travels in the URL
  (`/api/items?q=…`), so a proxy that logs URLs records it.
- **A stolen session.** Whoever holds a session cookie can make an
  enrollment link and register a passkey of their own.
  `admin sessions revoke` doesn't remove that passkey. After a suspected
  theft, run `admin passkey list`, delete every passkey you don't
  recognize with `admin passkey delete`, then run `admin sessions revoke`.
- **A too-wide `BECLIP_TRUSTED_PROXIES`.** A client whose address is in
  the list can set its own client IP, for the rate limits and the audit
  log. It can also pass the HTTPS check. Keep the list to the proxy's
  address. A trusted Docker gateway address can also cover other
  containers on that host.
- **Deleted data on disk.** Deleted and expired items stay as ciphertext
  in free database pages, in the write-ahead log and in older backups,
  until something overwrites them. Expiry isn't erasure against someone
  who has the key file and the database.
- **Your devices.** A compromised device or browser sees what you see. An
  item copied to a device's clipboard is out of BeClip's hands.
- **Denial of service** beyond the rate limits.

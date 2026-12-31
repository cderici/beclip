# BeClip

BeClip is a self-hosted, single-user clipboard that works in the browser.
Open one page on any device and see your clipboard history: pinned items
on top, then the rest, newest first. **Copy** puts an item on that
device's clipboard.

The name: beryllium oxide conducts heat almost as well as a metal while
staying an electrical insulator. BeClip aims to do the same with your
clipboard: move it fast, keep it sealed.

<p>
  <img src="docs/screenshots/desktop.png" alt="BeClip in a desktop browser: a pinned command, a link with a note, an image, a blurred sensitive item and a PDF file" width="480">
  <img src="docs/screenshots/phone.png" alt="BeClip on a phone, with a Share button on each card" width="284">
</p>

## What it does

- **History and pins:** pinned items stay on top. The rest is kept for 30
  days or 500 items, whichever comes first.
- **Copy:** one click puts text, or an image as PNG, on the device's
  clipboard. Files have a Download button instead.
- **Adding:** paste anywhere on the page, drop images and files on it, or
  type into the box. Images and files can be up to 20 MiB by default.
- **Android:** BeClip installs as an app and appears in the share sheet,
  so other apps can send it text, links, images and files. It asks before
  it adds a share, and you can type a note there. Where the browser has a
  share sheet, each card has a Share button.
- **Live:** every open page shows new items at once.
- **Notes:** a one-line note on any item says what it is for. Type it
  while adding the item, or later on its card. Search finds items by their
  notes too.
- **Sensitive items:** blurred until tapped, and deleted 15 minutes after
  being marked. Their note stays readable.
- **Passkeys only:** no passwords. A signed-in device can add another one.
- **Encrypted at rest:** item contents, file names and notes are encrypted
  with a key kept outside the data folder. Backups are encrypted with
  [age](https://age-encryption.org).

## Running it

BeClip runs as one container, or one binary, behind a reverse proxy that
terminates TLS. You need:

- a domain name with HTTPS, because passkeys require it;
- a reverse proxy such as Traefik, Caddy or nginx;
- Docker with compose, or a Linux host for the release binary;
- a key file with 32 random bytes in base64.

Each release publishes the image `ghcr.io/cderici/beclip:<version>` for
linux/amd64 and linux/arm64. The binaries are on
https://github.com/cderici/beclip/releases. The setup steps, with the
command that makes the key file, are in [deploy/README.md](deploy/README.md).

## Security

[SECURITY.md](SECURITY.md) says how to report a vulnerability.
[docs/threat-model.md](docs/threat-model.md) says what BeClip protects and
what it doesn't.

## Development

The server is Go and embeds the page, which is TypeScript bundled with
esbuild. [DESIGN.md](DESIGN.md) describes the design.

- `make build` builds the `beclip` binary. It needs Go at the version in
  go.mod.
- `make test` runs the type checks, the page's unit tests, `go vet` and
  the Go tests with the race detector. It also needs Node 18 or newer, and
  a C compiler for the race detector.
- `make e2e` runs a browser test against the compose stack. It needs
  Docker with compose, openssl and curl.

## License

MIT, see [LICENSE](LICENSE). The bundled fonts (Inter, Geist and
JetBrains Mono) are under the SIL Open Font License, in
[web/fonts](web/fonts).

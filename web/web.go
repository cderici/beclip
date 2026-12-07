// Package web holds the BeClip web page: index.html, style.css, the logo
// favicon.svg, the fonts, the app manifest and its icons, and the bundled
// scripts dist/app.js and dist/sw.js (the service worker that receives
// shares), which "make build" produces from src/.
package web

import "embed"

// Files holds index.html, style.css, favicon.svg, manifest.webmanifest,
// icons/ (the app icons), fonts/ (the woff2 files and their licenses),
// dist/app.js and dist/sw.js (dist/ holds only a placeholder until the
// bundles are built).
// Browsers keep font files for a year, so a changed font goes in under a
// new file name.
//
// The icons are favicon.svg rendered with ImageMagick, for example
// "convert -background none -density 2000 favicon.svg -resize 512x512
// -depth 8 -strip icons/icon-512.png". The maskable icon draws the same
// logo at 62 % of its size on a square of the background colour, so it
// stays inside Android's safe zone.
//
//go:embed index.html style.css favicon.svg manifest.webmanifest icons fonts all:dist
var Files embed.FS

// Package web holds the BeClip web page: index.html, style.css, the logo
// favicon.svg, the fonts and the bundled script dist/app.js, which
// "make build" produces from src/.
package web

import "embed"

// Files holds index.html, style.css, favicon.svg, fonts/ (the woff2 files
// and their licenses) and dist/app.js (dist/ holds only a placeholder until
// the bundle is built). Browsers keep font files for a year, so a changed
// font goes in under a new file name.
//
//go:embed index.html style.css favicon.svg fonts all:dist
var Files embed.FS

// Package web holds the BeClip web page: index.html, style.css and the
// bundled script dist/app.js, which "make build" produces from src/.
package web

import "embed"

// Files holds index.html, style.css and dist/app.js (dist/ holds only a
// placeholder until the bundle is built).
//
//go:embed index.html style.css all:dist
var Files embed.FS

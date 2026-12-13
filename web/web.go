// Package web holds the page template, its style sheet and its script,
// embedded in the binary.
package web

import "embed"

// FS holds page.html, style.css and app.js.
//
//go:embed page.html style.css app.js
var FS embed.FS

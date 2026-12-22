// Package web embeds the single-page multi-account console served by farmd.
package web

import _ "embed"

// IndexHTML is the self-contained dashboard page (inline CSS and JavaScript).
//
//go:embed index.html
var IndexHTML []byte

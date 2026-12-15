package web

import "embed"

// Files embeds all built-in Ownmem web UI assets and the Chrome extension
// without pulling in embed.go itself.
//
//go:embed *.html *.tmpl *.js *.css *.svg *.txt extension vendor
var Files embed.FS

// Package docs embeds the API reference so the console can show it.
package docs

import _ "embed"

// API is docs/api.md.
//
//go:embed api.md
var API string

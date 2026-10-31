// Package docs embeds the API reference served at GET /api/docs.
package docs

import _ "embed"

//go:embed API.md
var API []byte

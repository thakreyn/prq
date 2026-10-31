// Package web embeds the dashboard. The files live in web/static.
package web

import "embed"

//go:embed static
var FS embed.FS

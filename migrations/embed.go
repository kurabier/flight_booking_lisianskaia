// Package migrations embeds SQL migrations of both services into the binaries,
// so they are applied automatically on startup.
package migrations

import "embed"

//go:embed flight/*.sql
var Flight embed.FS

//go:embed booking/*.sql
var Booking embed.FS

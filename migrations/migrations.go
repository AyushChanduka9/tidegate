// Package migrations embeds the SQL files so one binary carries its schema.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

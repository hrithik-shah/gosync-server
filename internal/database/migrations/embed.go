// Package migrations holds the versioned SQL schema migrations, applied
// in filename order by goose. Never edit a migration that has been
// released; add a new one instead.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

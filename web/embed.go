// Package web holds the built dashboard.
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:dist
var built embed.FS

// Dashboard is the built dashboard's files.
func Dashboard() fs.FS {
	files, err := fs.Sub(built, "dist")
	if err != nil {
		panic(fmt.Errorf("embedded dashboard: %w", err))
	}
	if _, err := fs.Stat(files, "index.html"); err != nil {
		panic(fmt.Errorf("embedded dashboard was not built, run moon run :web: %w", err))
	}
	return files
}

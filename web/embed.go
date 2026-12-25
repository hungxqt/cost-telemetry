//go:build webui

// Package webui embeds the built SPA (web/dist) into the API binary when it is
// built with -tags webui, as the backend image does after "npm run build".
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the built SPA, rooted at dist.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}

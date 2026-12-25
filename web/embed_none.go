//go:build !webui

// Package webui embeds the built SPA (web/dist) into the API binary when it is
// built with -tags webui. Without the tag there is no SPA; local development
// serves it with Vite.
package webui

import "io/fs"

// FS returns nil: this binary was built without the SPA.
func FS() fs.FS { return nil }

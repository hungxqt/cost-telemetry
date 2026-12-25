// Package buildinfo exposes version information injected at build time.
package buildinfo

import "runtime/debug"

// version and commit are set at build time with
// -ldflags "-X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.version=... -X github.com/hungxqt/cost-telemetry/internal/platform/buildinfo.commit=...".
var (
	version = "dev"
	commit  = ""
)

// Info describes the running build.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
}

// Get returns build information. When the commit was not injected, it falls
// back to the VCS revision recorded by the Go toolchain.
func Get() Info {
	info := Info{Version: version, Commit: commit}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	info.GoVersion = bi.GoVersion
	if info.Commit == "" {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" {
				info.Commit = s.Value
			}
		}
	}
	return info
}

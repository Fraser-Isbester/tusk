// Package version reports the build version of the tusk binaries.
//
// Release builds stamp Version, Commit and Date via -ldflags -X. Binaries
// built without stamping (go build, go install) fall back to the module and
// VCS information the Go toolchain embeds in the binary.
package version

import (
	"runtime/debug"
	"strings"
)

// Set via -ldflags "-X github.com/fraser-isbester/tusk/internal/version.Version=..."
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

const shortCommitLen = 7

// readBuildInfo is a seam so tests can inject build info.
var readBuildInfo = debug.ReadBuildInfo

// String renders the version, e.g. "v0.2.0 (abc1234, 2026-01-02)".
func String() string {
	return render(Version, Commit, Date, readBuildInfo)
}

func render(version, commit, date string, read func() (*debug.BuildInfo, bool)) string {
	if version == "dev" || version == "" {
		version = "dev"
		if info, ok := read(); ok {
			if v := info.Main.Version; v != "" && v != "(devel)" {
				version = v
			}
			for _, s := range info.Settings {
				switch s.Key {
				case "vcs.revision":
					if commit == "" {
						commit = s.Value
					}
				case "vcs.time":
					if date == "" {
						date = s.Value
					}
				}
			}
		}
	}

	if version != "dev" && !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	if len(commit) > shortCommitLen {
		commit = commit[:shortCommitLen]
	}
	if i := strings.IndexByte(date, 'T'); i >= 0 {
		date = date[:i]
	}

	var meta []string
	if commit != "" {
		meta = append(meta, commit)
	}
	if date != "" {
		meta = append(meta, date)
	}
	if len(meta) == 0 {
		return version
	}
	return version + " (" + strings.Join(meta, ", ") + ")"
}

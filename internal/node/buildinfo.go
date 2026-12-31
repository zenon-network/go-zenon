package node

import (
	"regexp"
	"runtime/debug"
	"strings"
)

// Placeholders reported when neither the linker (-X main.Version, -X
// main.Commit) nor the Go toolchain recorded where a binary was built from,
// e.g. `go build -buildvcs=false` or `go test`.
const (
	DefaultVersion = "devel"
	DefaultCommit  = "unknown"
)

// commitLen is the number of hex digits Go keeps of a revision in a
// pseudo-version; ResolveBuildCommit shortens VCS revisions to match.
const commitLen = 12

// pseudoVersionCommit matches the timestamp and revision that end a Go
// pseudo-version, e.g. v0.0.0-20261231093117-22b084988a1d or
// v1.0.1-0.20270102030405-22b084988a1d+dirty.
var pseudoVersionCommit = regexp.MustCompile(`[-.][0-9]{14}-([0-9a-f]{12})(\+[0-9A-Za-z.-]+)?$`)

// ResolveBuildVersion returns explicit when it is non-empty and differs from
// DefaultVersion; otherwise it returns the main-module version recorded by the
// Go toolchain (the release tag, or a pseudo-version naming the commit),
// falling back to DefaultVersion when none was recorded.
func ResolveBuildVersion(explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" && trimmed != DefaultVersion {
		return trimmed
	}
	return versionFromBuildInfo(readBuildInfo())
}

// ResolveBuildCommit returns explicit when it is non-empty and differs from
// DefaultCommit; otherwise it returns the revision recorded by the Go
// toolchain: the VCS revision of a source checkout (12-char hex, + "-dirty"
// when modified), or the revision in the pseudo-version of a
// `go install <module>@<version>` build. It falls back to DefaultCommit when
// neither was recorded.
func ResolveBuildCommit(explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" && trimmed != DefaultCommit {
		return trimmed
	}
	return commitFromBuildInfo(readBuildInfo())
}

func readBuildInfo() *debug.BuildInfo {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	return info
}

func versionFromBuildInfo(info *debug.BuildInfo) string {
	if info == nil || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return DefaultVersion
	}
	return info.Main.Version
}

func commitFromBuildInfo(info *debug.BuildInfo) string {
	if info == nil {
		return DefaultCommit
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = strings.TrimSpace(s.Value)
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		if m := pseudoVersionCommit.FindStringSubmatch(info.Main.Version); m != nil {
			return m[1]
		}
		return DefaultCommit
	}
	if len(rev) > commitLen {
		rev = rev[:commitLen]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

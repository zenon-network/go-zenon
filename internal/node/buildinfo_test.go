package node

import (
	"runtime/debug"
	"testing"
)

func TestResolveBuildInfoExplicitWins(t *testing.T) {
	if got := ResolveBuildVersion(" v1.2.3 "); got != "v1.2.3" {
		t.Errorf("ResolveBuildVersion(explicit) = %q, want v1.2.3", got)
	}
	if got := ResolveBuildCommit(" deadbeef1234 "); got != "deadbeef1234" {
		t.Errorf("ResolveBuildCommit(explicit) = %q, want deadbeef1234", got)
	}

	// The placeholders are what an unstamped binary passes in, so they must
	// resolve exactly like an empty value instead of being reported as given.
	info := readBuildInfo()
	for _, unset := range []string{"", " ", DefaultVersion} {
		if got, want := ResolveBuildVersion(unset), versionFromBuildInfo(info); got != want {
			t.Errorf("ResolveBuildVersion(%q) = %q, want %q", unset, got, want)
		}
	}
	for _, unset := range []string{"", " ", DefaultCommit} {
		if got, want := ResolveBuildCommit(unset), commitFromBuildInfo(info); got != want {
			t.Errorf("ResolveBuildCommit(%q) = %q, want %q", unset, got, want)
		}
	}
}

func TestVersionAndCommitFromBuildInfo(t *testing.T) {
	const revision = "22b084988a1d0f3a5c6b7d8e9f0a1b2c3d4e5f60"
	build := func(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: version}, Settings: settings}
	}
	rev := debug.BuildSetting{Key: "vcs.revision", Value: revision}
	clean := debug.BuildSetting{Key: "vcs.modified", Value: "false"}
	dirty := debug.BuildSetting{Key: "vcs.modified", Value: "true"}

	tests := []struct {
		name        string
		info        *debug.BuildInfo
		wantVersion string
		wantCommit  string
	}{
		{"no build info", nil, DefaultVersion, DefaultCommit},
		{"nothing recorded", build(""), DefaultVersion, DefaultCommit},
		{"go build -buildvcs=false", build("(devel)"), DefaultVersion, DefaultCommit},
		{
			"checkout without a tag", build("v0.0.0-20261231093117-22b084988a1d", rev, clean),
			"v0.0.0-20261231093117-22b084988a1d", "22b084988a1d",
		},
		{
			"checkout on a tag", build("v1.0.0", rev, clean),
			"v1.0.0", "22b084988a1d",
		},
		{
			"modified checkout", build("v1.0.0+dirty", rev, dirty),
			"v1.0.0+dirty", "22b084988a1d-dirty",
		},
		{
			"short revision", build("(devel)", debug.BuildSetting{Key: "vcs.revision", Value: "22b0849"}),
			DefaultVersion, "22b0849",
		},
		{
			"go install of a branch", build("v0.0.0-20261231093117-22b084988a1d"),
			"v0.0.0-20261231093117-22b084988a1d", "22b084988a1d",
		},
		{
			"go install after a release", build("v1.0.1-0.20270102030405-22b084988a1d"),
			"v1.0.1-0.20270102030405-22b084988a1d", "22b084988a1d",
		},
		{
			"go install after a pre-release", build("v1.0.0-rc1.0.20270102030405-22b084988a1d+incompatible"),
			"v1.0.0-rc1.0.20270102030405-22b084988a1d+incompatible", "22b084988a1d",
		},
		{"go install of a release", build("v1.0.0"), "v1.0.0", DefaultCommit},
		{"go install of a pre-release", build("v1.0.0-rc1"), "v1.0.0-rc1", DefaultCommit},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := versionFromBuildInfo(tc.info); got != tc.wantVersion {
				t.Errorf("version = %q, want %q", got, tc.wantVersion)
			}
			if got := commitFromBuildInfo(tc.info); got != tc.wantCommit {
				t.Errorf("commit = %q, want %q", got, tc.wantCommit)
			}
		})
	}
}

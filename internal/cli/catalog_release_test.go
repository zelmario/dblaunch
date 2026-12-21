package cli

import "testing"

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.2.0", "0.1.9", true},
		{"v0.1.10", "v0.1.9", true},
		{"v1.0.0", "1.0.0", false},
		{"v0.9.0", "1.0.0", false},
		{"v1.0.1", "1.0.0-rc1", true},
		{"catalog", "1.0.0", false},
		{"v1.0.0", "dev", false},
	} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestReleaseArchive(t *testing.T) {
	for _, c := range []struct{ os, arch, want string }{
		{"linux", "amd64", "dblaunch_Linux_x86_64.tar.gz"},
		{"darwin", "arm64", "dblaunch_Darwin_arm64.tar.gz"},
		{"windows", "amd64", "dblaunch_Windows_x86_64.zip"},
	} {
		if got := releaseArchive(c.os, c.arch); got != c.want {
			t.Errorf("releaseArchive(%s, %s) = %s, want %s", c.os, c.arch, got, c.want)
		}
	}
}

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

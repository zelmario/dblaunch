package catalog

import (
	"errors"
	"strings"
	"testing"
)

// TestSampleCatalog checks the generator's real output for four products
// on el8 and el9 x86_64 (testdata/catalog-sample.json.gz, regenerate with
// the command in docs/CATALOG.md).
func TestSampleCatalog(t *testing.T) {
	c, err := Load("testdata/catalog-sample.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	latest := []struct{ keyword, os, series string }{
		{"percona-server", "el8", "9.7"},
		{"percona-server", "el9", "9.7"},
		{"percona-xtradb-cluster", "el9", "8.4"}, // 9.7 is preview
		{"percona-server-mongodb", "el9", "8.0"}, // 8.3 is preview
		{"postgresql", "el9", "19"},
		{"postgresql", "el8", "18"}, // PGDG has no 19 for el8
	}
	for _, tt := range latest {
		r, err := c.Resolve(tt.keyword, "", tt.os, "x86_64")
		if err != nil {
			t.Errorf("%s on %s: %v", tt.keyword, tt.os, err)
			continue
		}
		if r.Series != tt.series {
			t.Errorf("%s on %s: latest is %s (series %s), want series %s", tt.keyword, tt.os, r.Version, r.Series, tt.series)
		}
	}

	for name, p := range c.Products {
		for _, r := range p.Releases {
			if len(r.Packages) == 0 || r.Repo.BaseURL == "" || r.Repo.Kind != "rpm" || r.PackageVersion == "" {
				t.Fatalf("%s %s %s: incomplete release %+v", name, r.Version, r.OS, r)
			}
			if p.SeriesStatus(r.Series) == "" {
				t.Fatalf("%s: series %s has no status", name, r.Series)
			}
			suffix := "." + r.OS + "."
			if name == "postgresql" {
				suffix = "PGDG.rhel" + strings.TrimPrefix(r.OS, "el")
			}
			if !strings.Contains(r.Packages[0], suffix) {
				t.Errorf("%s %s: main package %s is not built for %s", name, r.Version, r.Packages[0], r.OS)
			}
		}
	}

	r, err := c.Resolve("percona-server", "8.0", "el9", "x86_64")
	if err != nil || r.Series != "8.0" || !strings.HasPrefix(r.Packages[0], "percona-server-server-8.0.") {
		t.Errorf("percona-server 8.0: %+v %v", r, err)
	}
	if _, err := c.Resolve("postgresql", "19", "el8", "x86_64"); !errors.Is(err, ErrNoVersion) {
		t.Errorf("postgresql 19 on el8: want ErrNoVersion, got %v", err)
	}
	if _, err := c.Resolve("percona-server", "", "el9", "aarch64"); !errors.Is(err, ErrNoPlatform) {
		t.Errorf("aarch64 is not in the sample: %v", err)
	}
}

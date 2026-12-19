package catalog

import (
	"os"
	"testing"
)

// TestParityResolve checks, on a freshly generated catalogue, the
// combinations that anydbver offers and that the generator once missed:
// PGDG end-of-life majors, sles15, old MariaDB series and PSMDB 4.2 and
// older. It needs the network-built file, so it runs only when
// DBLAUNCH_CATALOG_CHECK names it:
//
//	DBLAUNCH_CATALOG_CHECK=/path/catalog.json.gz go test ./internal/catalog -run Parity -v
func TestParityResolve(t *testing.T) {
	path := os.Getenv("DBLAUNCH_CATALOG_CHECK")
	if path == "" {
		t.Skip("DBLAUNCH_CATALOG_CHECK is not set")
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ keyword, spec, os, arch string }{
		{"postgresql", "12", "el8", "x86_64"},
		{"postgresql", "13", "el8", "x86_64"},
		{"postgresql", "9.6", "el7", "x86_64"},
		{"postgresql", "9.5", "el7", "x86_64"},
		{"postgresql", "9.6", "el8", "x86_64"},
		{"postgresql", "10", "el7", "x86_64"},
		{"postgresql", "11", "el8", "x86_64"},
		{"postgresql", "17", "sles15", "x86_64"},
		{"postgresql", "", "sles15", "x86_64"},
		{"postgresql", "9.6", "jammy", "x86_64"},
		{"postgresql", "8.4", "bookworm", "x86_64"},
		{"mariadb", "10.1", "el7", "x86_64"},
		{"mariadb", "10.2", "el7", "aarch64"},
		{"mariadb", "10.3", "el8", "x86_64"},
		{"mariadb", "10.4", "el8", "aarch64"},
		{"mariadb", "10.5", "el7", "x86_64"},
		{"mariadb", "", "el7", "x86_64"},
		{"percona-server-mongodb", "4.2", "el7", "x86_64"},
		{"percona-server-mongodb", "4.2", "el8", "x86_64"},
		{"percona-server-mongodb", "4.0", "el8", "x86_64"},
		{"percona-server-mongodb", "3.6", "el7", "x86_64"},
		{"percona-server-mongodb", "3.6", "el8", "x86_64"},
		{"percona-server-mongodb", "3.4", "el7", "x86_64"},
		{"percona-server-mongodb", "3.2", "el7", "x86_64"},
		{"percona-server-mongodb", "3.0", "el7", "x86_64"},
	} {
		r, err := c.Resolve(tt.keyword, tt.spec, tt.os, tt.arch)
		if err != nil {
			t.Errorf("%s:%s on %s/%s: %v", tt.keyword, tt.spec, tt.os, tt.arch, err)
			continue
		}
		t.Logf("%s:%s on %s/%s -> %s from %s (%s)", tt.keyword, tt.spec, tt.os, tt.arch, r.Version, r.Repo.Name, r.Repo.BaseURL)
	}
}

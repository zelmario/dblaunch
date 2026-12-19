package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fixture(t *testing.T) *Catalog {
	t.Helper()
	c, err := Load("testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"8.4.10", "8.4.9", 1},
		{"8.4.9", "8.4.10", -1},
		{"8.0.40-31", "8.0.40-3", 1},
		{"8.0.40-3", "8.0.40-31", -1},
		{"8.4", "8.4.1", -1},
		{"8.4.1", "8.4", 1},
		{"17.10-1", "17.2-1", 1},
		{"8.4.3-3", "8.4.3-3", 0},
		{"010", "10", 0},
		{"26.10", "26.9", 1},
		{"1.0.1", "1.0.rc1", 1},
		{"8.0.40-31", "8.0.40.5", -1},
		{"9.7", "26.7", -1},
		{"99999999999999999999", "9", 1},
	}
	for _, tt := range tests {
		if got := CompareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestResolve(t *testing.T) {
	c := fixture(t)
	tests := []struct {
		name, keyword, spec, os, arch string
		want                          string
	}{
		{"latest picks newest lts series", "percona-server", "", "el9", "x86_64", "9.7.1-1"},
		{"latest keyword", "percona-server", "latest", "el9", "x86_64", "9.7.1-1"},
		{"latest falls back to an lts series the OS has", "percona-server", "", "el8", "x86_64", "8.4.13-13"},
		{"latest per arch", "percona-server", "latest", "el9", "aarch64", "8.4.13-13"},
		{"latest skips preview series", "percona-server-mongodb", "", "el9", "x86_64", "8.0.12-4"},
		{"latest uses ga when no lts", "postgresql", "", "el9", "x86_64", "19.0-1"},
		{"latest ga per OS", "postgresql", "", "el8", "x86_64", "18.1-1"},
		{"latest skips eol", "pmm-client", "", "el9", "x86_64", "3.12.0-1"},
		{"exact", "percona-server", "8.4.9-9", "el9", "x86_64", "8.4.9-9"},
		{"series prefix", "percona-server", "8.4", "el8", "x86_64", "8.4.13-13"},
		{"major prefix", "percona-server", "8", "el9", "x86_64", "8.4.13-13"},
		{"natural order within series", "percona-server", "8.4", "el9", "x86_64", "8.4.13-13"},
		{"8.4.1 does not match 8.4.13", "percona-server", "8.4.1", "el9", "x86_64", "8.4.1-1"},
		{"build suffix order", "percona-server", "8.0.40", "el8", "x86_64", "8.0.40-31"},
		{"exact short build", "percona-server", "8.0.40-3", "el8", "x86_64", "8.0.40-3"},
		{"pg major", "postgresql", "17", "el8", "x86_64", "17.10-1"},
		{"pg minor", "postgresql", "17.2", "el8", "x86_64", "17.2-1"},
		{"explicit eol series", "postgresql", "13", "el8", "x86_64", "13.20-1"},
		{"explicit preview series", "percona-server-mongodb", "8.3", "el9", "x86_64", "8.3.1-1"},
		{"spec is trimmed", "pmm-client", " 2 ", "el9", "x86_64", "2.44.1-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := c.Resolve(tt.keyword, tt.spec, tt.os, tt.arch)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if r.Version != tt.want || r.OS != tt.os || r.Arch != tt.arch {
				t.Errorf("got %s %s/%s, want %s %s/%s", r.Version, r.OS, r.Arch, tt.want, tt.os, tt.arch)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	c := fixture(t)

	_, err := c.Resolve("percona-servr", "8.4", "el9", "x86_64")
	var up *UnknownProductError
	if !errors.Is(err, ErrUnknownProduct) || !errors.As(err, &up) {
		t.Fatalf("want UnknownProductError, got %v", err)
	}
	if !contains(up.Known, "percona-server") {
		t.Errorf("Known = %v", up.Known)
	}

	_, err = c.Resolve("percona-server", "8.4", "el7", "x86_64")
	var np *NoPlatformError
	if !errors.Is(err, ErrNoPlatform) || !errors.As(err, &np) {
		t.Fatalf("want NoPlatformError, got %v", err)
	}
	if want := []string{"el8/x86_64", "el9/aarch64", "el9/x86_64"}; !reflect.DeepEqual(np.Available, want) {
		t.Errorf("Available = %v, want %v", np.Available, want)
	}
	if !strings.Contains(err.Error(), "el9/aarch64") {
		t.Errorf("message lacks platforms: %s", err)
	}

	tests := []struct {
		name, keyword, spec, os, arch string
		nearest                       string
		elsewhere                     []string
	}{
		{"unknown patch", "percona-server", "8.4.11", "el9", "x86_64", "8.4.10-10", nil},
		{"unknown series", "percona-server", "8.1", "el9", "x86_64", "8.0.40-31", nil},
		{"exists on another OS", "percona-server", "9.7", "el8", "x86_64", "8.4.13-13", []string{"el9/x86_64"}},
		{"exists on another arch", "percona-server", "8.0", "el9", "aarch64", "8.4.13-13", []string{"el8/x86_64", "el9/x86_64"}},
		{"no partial token match", "postgresql", "1", "el8", "x86_64", "13.20-1", nil},
		{"only preview", "preview-only", "", "el9", "x86_64", "1.0.0-1", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.Resolve(tt.keyword, tt.spec, tt.os, tt.arch)
			var nv *NoVersionError
			if !errors.Is(err, ErrNoVersion) || !errors.As(err, &nv) {
				t.Fatalf("want NoVersionError, got %v", err)
			}
			if nv.Nearest != tt.nearest {
				t.Errorf("Nearest = %q, want %q", nv.Nearest, tt.nearest)
			}
			if !reflect.DeepEqual(nv.Elsewhere, tt.elsewhere) {
				t.Errorf("Elsewhere = %v, want %v", nv.Elsewhere, tt.elsewhere)
			}
			if errors.Is(err, ErrNoPlatform) || errors.Is(err, ErrUnknownProduct) {
				t.Errorf("error matches the wrong sentinel")
			}
		})
	}
}

func TestVersions(t *testing.T) {
	c := fixture(t)
	rels, err := c.Versions("percona-server", "el9", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rels {
		got = append(got, r.Version)
	}
	want := []string{"9.7.1-1", "8.4.13-13", "8.4.10-10", "8.4.9-9", "8.4.1-1", "8.0.40-31", "8.0.40-3", "8.0.39-30"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Versions = %v, want %v", got, want)
	}

	all, err := c.Versions("percona-server", "", "")
	if err != nil || len(all) != 16 {
		t.Errorf("all platforms: %d releases, err %v", len(all), err)
	}
	if _, err := c.Versions("percona-server", "noble", "x86_64"); !errors.Is(err, ErrNoPlatform) {
		t.Errorf("want ErrNoPlatform, got %v", err)
	}
	if _, err := c.Versions("nope", "", ""); !errors.Is(err, ErrUnknownProduct) {
		t.Errorf("want ErrUnknownProduct, got %v", err)
	}
}

func TestResolveReturnsCopy(t *testing.T) {
	c := fixture(t)
	r, _ := c.Resolve("pmm-client", "3", "el9", "x86_64")
	r.Version = "changed"
	r2, _ := c.Resolve("pmm-client", "3", "el9", "x86_64")
	if r2.Version != "3.12.0-1" {
		t.Errorf("Resolve result aliases the catalogue: %s", r2.Version)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	c := fixture(t)
	dir := t.TempDir()
	for _, name := range []string{"c.json", "c.json.gz"} {
		p := filepath.Join(dir, name)
		if err := c.Save(p); err != nil {
			t.Fatal(err)
		}
		c2, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(c, c2) {
			t.Errorf("%s: round trip changed the catalogue", name)
		}
	}
	gz, _ := os.ReadFile(filepath.Join(dir, "c.json.gz"))
	if len(gz) < 2 || gz[0] != 0x1f || gz[1] != 0x8b {
		t.Error("c.json.gz is not gzip")
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"schema_version": 99, "products": {}}`), 0o644)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), "schema version 99") {
		t.Errorf("want schema error, got %v", err)
	}
	notgz := filepath.Join(dir, "x.json.gz")
	os.WriteFile(notgz, []byte(`{}`), 0o644)
	if _, err := Load(notgz); err == nil {
		t.Error("want gzip error")
	}
	if _, err := Load(filepath.Join(dir, "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("want not exist, got %v", err)
	}
}

func TestCuratedSeries(t *testing.T) {
	cur, err := CuratedSeries()
	if err != nil {
		t.Fatal(err)
	}
	if cur["percona-server"]["8.4"] != StatusLTS {
		t.Errorf("percona-server 8.4 = %q", cur["percona-server"]["8.4"])
	}
	if _, ok := cur["_comment"]; ok {
		t.Error("comment key parsed as a product")
	}
	tests := []struct {
		series, want string
		listed       bool
	}{
		{"8.4", StatusLTS, true},
		{"8.0", StatusEOL, true},
		{"5.1", StatusEOL, false},
		{"10.0", StatusGA, false},
	}
	for _, tt := range tests {
		st, listed := SeriesStatusFor(cur["percona-server"], tt.series)
		if st != tt.want || listed != tt.listed {
			t.Errorf("SeriesStatusFor(%s) = %s %v, want %s %v", tt.series, st, listed, tt.want, tt.listed)
		}
	}
	if st, _ := SeriesStatusFor(nil, "1.2"); st != StatusGA {
		t.Errorf("uncurated product: %s", st)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

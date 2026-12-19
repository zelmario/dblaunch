package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/zelmario/dblaunch/internal/catalog"
)

const primaryXML = `<?xml version="1.0" encoding="UTF-8"?>
<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="6">
<package type="rpm"><name>percona-server-server</name><arch>x86_64</arch><version epoch="0" ver="8.4.3" rel="3.1.el9"/></package>
<package type="rpm"><name>percona-server-server</name><arch>x86_64</arch><version epoch="0" ver="8.4.3" rel="3.2.el9"/></package>
<package type="rpm"><name>percona-server-server</name><arch>src</arch><version epoch="0" ver="8.4.3" rel="3.2.el9"/></package>
<package type="rpm"><name>percona-server-client</name><arch>x86_64</arch><version epoch="0" ver="8.4.3" rel="3.2.el9"/></package>
<package type="rpm"><name>percona-server-server</name><arch>x86_64</arch><version epoch="0" ver="8.4.4" rel="4.1.el9"/></package>
<package type="rpm"><name>percona-mysql-shell</name><arch>x86_64</arch><version epoch="0" ver="8.4.1" rel="1.el9"/></package>
<package type="rpm"><name>percona-mysql-shell</name><arch>x86_64</arch><version epoch="0" ver="8.4.9" rel="1.el9"/></package>
<package type="rpm"><name>percona-telemetry</name><arch>noarch</arch><version epoch="1" ver="1.0" rel="2.el9"/></package>
</metadata>`

const packagesTxt = `Package: percona-server-server
Architecture: amd64
Version: 8.4.3-3-1.bookworm
Depends: percona-server-client (= 8.4.3-3-1.bookworm), percona-server-common (= 8.4.3-3-1.bookworm),
 libc6 (>= 2.34), debsums | other (= 1.0)

Package: percona-server-client
Architecture: amd64
Version: 8.4.3-3-1.bookworm
Depends: libperconaserverclient24 (= 8.4.3-3-1.bookworm)

Package: percona-server-common
Architecture: all
Version: 8.4.3-3-1.bookworm

Package: libperconaserverclient24
Architecture: amd64
Version: 8.4.3-3-1.bookworm

Package: libperconaserverclient24
Architecture: arm64
Version: 8.4.3-3-1.bookworm

Package: postgresql-17
Architecture: amd64
Version: 17.2-1.pgdg120+1

Package: percona-xtradb-cluster-server
Architecture: amd64
Version: 1:8.4.3-3-1.bookworm
`

func parsedPrimary(t *testing.T) index {
	t.Helper()
	ix, err := parsePrimary(strings.NewReader(primaryXML))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func parsedPackages(t *testing.T) index {
	t.Helper()
	ix, err := parsePackages(strings.NewReader(packagesTxt))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func TestParsePrimary(t *testing.T) {
	ix := parsedPrimary(t)
	if n := len(ix["percona-server-server"]); n != 3 {
		t.Errorf("want 3 binary percona-server-server, got %d", n)
	}
	p := ix["percona-telemetry"][0]
	if p.evr() != "1:1.0-2.el9" || p.Arch != "noarch" {
		t.Errorf("got %+v", p)
	}
}

func TestPrimaryHref(t *testing.T) {
	md := `<repomd><data type="filelists"><location href="repodata/f.xml.gz"/></data>
<data type="primary"><location href="repodata/abc-primary.xml.gz"/></data></repomd>`
	h, err := primaryHref([]byte(md))
	if err != nil || h != "repodata/abc-primary.xml.gz" {
		t.Errorf("got %q %v", h, err)
	}
	if _, err := primaryHref([]byte(`<repomd></repomd>`)); err == nil {
		t.Error("want error without primary")
	}
}

func TestParsePackages(t *testing.T) {
	ix := parsedPackages(t)
	s := ix["percona-server-server"][0]
	wantDeps := []dep{
		{"percona-server-client", "8.4.3-3-1.bookworm"},
		{"percona-server-common", "8.4.3-3-1.bookworm"},
		{"other", "1.0"},
	}
	if !reflect.DeepEqual(s.Deps, wantDeps) {
		t.Errorf("deps = %v", s.Deps)
	}
	if s.Ver != "8.4.3-3" || s.Rel != "1.bookworm" {
		t.Errorf("split = %q %q", s.Ver, s.Rel)
	}
	x := ix["percona-xtradb-cluster-server"][0]
	if x.Epoch != "1" || x.evr() != "1:8.4.3-3-1.bookworm" {
		t.Errorf("epoch: %+v", x)
	}
}

func TestVendorVersion(t *testing.T) {
	tests := []struct {
		p    pkg
		want string
	}{
		{pkg{Ver: "8.4.3", Rel: "3.1.el9"}, "8.4.3-3"},
		{pkg{Ver: "8.0.40", Rel: "31.1.el8"}, "8.0.40-31"},
		{pkg{Ver: "17.2", Rel: "1PGDG.rhel9"}, "17.2-1"},
		{pkg{Ver: "8.4.3-3", Rel: "1.bookworm"}, "8.4.3-3"},
		{pkg{Ver: "17.2", Rel: "1.pgdg120+1"}, "17.2-1"},
		{pkg{Ver: "25.8.2.29", Rel: ""}, "25.8.2.29"},
		{pkg{Ver: "1.0", Rel: "rc1"}, "1.0"},
		{pkg{Ver: "11.4.4+maria~ubu2204", Rel: ""}, "11.4.4"},
		{pkg{Ver: "8.0.4", Rel: "1.el9"}, "8.0.4-1"},
	}
	for _, tt := range tests {
		if got := vendorVersion(tt.p); got != tt.want {
			t.Errorf("vendorVersion(%+v) = %q, want %q", tt.p, got, tt.want)
		}
	}
}

func TestSeries(t *testing.T) {
	if s := seriesN(2)("8.4.3-3"); s != "8.4" {
		t.Error(s)
	}
	if s := seriesN(1)("2.9.1-1"); s != "2" {
		t.Error(s)
	}
	if s := pgSeries("17.2-1"); s != "17" {
		t.Error(s)
	}
	if s := pgSeries("9.6.24-1"); s != "9.6" {
		t.Error(s)
	}
}

func TestBuildReleasesRPM(t *testing.T) {
	ix := parsedPrimary(t)
	pr := &product{Keyword: "percona-server", Series: seriesN(2)}
	src := source{Kind: "rpm", Rules: rules{
		Anchor:   re(`^percona-server-server$`),
		Optional: []string{"percona-server-client"},
		Latest:   []string{"percona-telemetry"},
		Extras:   map[string][]string{"mysql-shell": {"percona-mysql-shell"}},
	}}
	repo := catalog.Repo{Kind: "rpm", Name: "ps-84-lts-release"}
	rels := buildReleases(pr, src, repo, ix, target{"el9", "x86_64"})
	sort.Slice(rels, func(i, j int) bool { return rels[i].Version < rels[j].Version })
	if len(rels) != 2 {
		t.Fatalf("want 2 releases, got %d", len(rels))
	}
	r := rels[0]
	if r.Version != "8.4.3-3" || r.Series != "8.4" || r.PackageVersion != "8.4.3-3.2.el9" {
		t.Errorf("highest build should win: %+v", r)
	}
	want := []string{
		"percona-server-server-8.4.3-3.2.el9.x86_64",
		"percona-server-client-8.4.3-3.2.el9.x86_64",
		"percona-telemetry-1:1.0-2.el9.noarch",
	}
	if !reflect.DeepEqual(r.Packages, want) {
		t.Errorf("packages = %v", r.Packages)
	}
	if got := r.Extras["mysql-shell"]; !reflect.DeepEqual(got, []string{"percona-mysql-shell-8.4.1-1.el9.x86_64"}) {
		t.Errorf("nearest older shell: %v", got)
	}
	if got := rels[1].Extras["mysql-shell"]; !reflect.DeepEqual(got, []string{"percona-mysql-shell-8.4.1-1.el9.x86_64"}) {
		t.Errorf("8.4.4 shell: %v", got)
	}

	// A required companion missing at the same version drops the release.
	src.Rules.With = []string{"percona-server-client"}
	if rels := buildReleases(pr, src, repo, ix, target{"el9", "x86_64"}); len(rels) != 1 {
		t.Errorf("want only 8.4.3-3, got %d releases", len(rels))
	}
	// Another arch has nothing.
	if rels := buildReleases(pr, src, repo, ix, target{"el9", "aarch64"}); len(rels) != 0 {
		t.Errorf("aarch64: %d releases", len(rels))
	}
}

func TestBuildReleasesDebClosure(t *testing.T) {
	ix := parsedPackages(t)
	pr := &product{Keyword: "percona-server", Series: seriesN(2)}
	src := source{Kind: "deb", Rules: rules{Anchor: re(`^percona-server-server$`)}}
	rels := buildReleases(pr, src, catalog.Repo{Kind: "deb"}, ix, target{"bookworm", "x86_64"})
	if len(rels) != 1 {
		t.Fatalf("want 1 release, got %d", len(rels))
	}
	want := []string{
		"percona-server-server=8.4.3-3-1.bookworm",
		"percona-server-client=8.4.3-3-1.bookworm",
		"percona-server-common=8.4.3-3-1.bookworm",
		"libperconaserverclient24=8.4.3-3-1.bookworm",
	}
	if !reflect.DeepEqual(rels[0].Packages, want) {
		t.Errorf("packages = %v", rels[0].Packages)
	}
	if rels[0].Version != "8.4.3-3" {
		t.Errorf("version %s", rels[0].Version)
	}

	// Extras pin their own exact dependencies, not the main packages again.
	src.Rules.Extras = map[string][]string{"client": {"percona-server-client"}}
	rels = buildReleases(pr, src, catalog.Repo{Kind: "deb"}, ix, target{"bookworm", "x86_64"})
	if got := rels[0].Extras["client"]; !reflect.DeepEqual(got, []string{"percona-server-client=8.4.3-3-1.bookworm"}) {
		t.Errorf("extras = %v", got)
	}
}

func TestFetcherCache(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/missing":
			http.NotFound(w, r)
		case "/repodata/abc-primary.xml.gz":
			w.Write([]byte("immutable"))
		default:
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			w.Write([]byte("hello"))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()

	f := newFetcher(dir, time.Hour, 2)
	for _, p := range []string{"/x", "/repodata/abc-primary.xml.gz"} {
		if b, err := f.get(srv.URL + p); err != nil || len(b) == 0 {
			t.Fatalf("%s: %q %v", p, b, err)
		}
	}
	if _, err := f.get(srv.URL + "/missing"); err != errNotFound {
		t.Fatalf("want errNotFound, got %v", err)
	}
	if hits != 3 {
		t.Fatalf("hits = %d", hits)
	}

	// Fresh cache: no requests at all, 404 included.
	f = newFetcher(dir, time.Hour, 2)
	f.get(srv.URL + "/x")
	f.get(srv.URL + "/repodata/abc-primary.xml.gz")
	if _, err := f.get(srv.URL + "/missing"); err != errNotFound {
		t.Fatalf("cached 404: %v", err)
	}
	if hits != 3 {
		t.Errorf("fresh cache made requests: hits = %d", hits)
	}

	// Stale cache: a conditional request for the mutable file only.
	f = newFetcher(dir, 0, 2)
	b, err := f.get(srv.URL + "/x")
	if err != nil || string(b) != "hello" {
		t.Fatalf("revalidated: %q %v", b, err)
	}
	f.get(srv.URL + "/repodata/abc-primary.xml.gz")
	if hits != 4 || f.notModified.Load() != 1 {
		t.Errorf("hits = %d, not modified = %d", hits, f.notModified.Load())
	}
}

func TestParseRPMListing(t *testing.T) {
	html := `<a href="../">../</a>
<a href="postgresql18-server-18.1-1PGDG.rhel10.1.x86_64.rpm">x</a>
<a href="postgresql18-18.1-1PGDG.rhel10.1.x86_64.rpm">x</a>
<a href="postgresql18-18.1-1PGDG.rhel10.1.src.rpm">x</a>
<a href="repodata/">repodata/</a>`
	ix := parseRPMListing([]byte(html))
	p := ix["postgresql18-server"]
	if len(p) != 1 || p[0].Ver != "18.1" || p[0].Rel != "1PGDG.rhel10.1" || p[0].Arch != "x86_64" {
		t.Errorf("got %+v", p)
	}
	if len(ix) != 2 {
		t.Errorf("want 2 names, got %d", len(ix))
	}
}

func TestDecompressGzipPadding(t *testing.T) {
	var buf bytes.Buffer
	for _, s := range []string{"Package: a\n", "Package: b\n"} {
		zw := gzip.NewWriter(&buf)
		zw.Write([]byte(s))
		zw.Close()
	}
	buf.Write(make([]byte, 512)) // trailing zero padding
	r, err := decompress("x/Packages.gz", buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	if err != nil || string(b) != "Package: a\nPackage: b\n" {
		t.Errorf("got %q %v", b, err)
	}
	if _, err := decompress("x/primary.xml.zst", []byte{0x28, 0xb5}); !errors.Is(err, errUnsupported) {
		t.Errorf("zst: %v", err)
	}
	r, _ = decompress("x/Packages", []byte("plain"))
	if b, _ := io.ReadAll(r); string(b) != "plain" {
		t.Errorf("plain: %q", b)
	}
}

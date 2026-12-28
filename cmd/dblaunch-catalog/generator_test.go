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

func TestPgSeriesOld(t *testing.T) {
	for v, want := range map[string]string{"8.4.22-9": "8.4", "9.0.23-10": "9.0", "10.23-9": "10", "19.0-1": "19"} {
		if got := pgSeries(v); got != want {
			t.Errorf("pgSeries(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestPgdgRPMRepos(t *testing.T) {
	repos, err := pgdgRPM(nil, target{"el8", "x86_64"})
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2*len(pgMajors) {
		t.Fatalf("want a live and an archive repository per major, got %d", len(repos))
	}
	byName := map[string]catalog.Repo{}
	for _, r := range repos {
		byName[r.Name] = r
	}
	r := byName["pgdg12-archive"]
	if r.BaseURL != "https://yum-archive.postgresql.org/12/redhat/rhel-8-x86_64/" || r.GPGKey != pgdgKeys+"PGDG-RPM-GPG-KEY-RHEL" || r.Module != "postgresql" {
		t.Errorf("pgdg12-archive: %+v", r)
	}
	if r := byName["pgdg96"]; r.BaseURL != "https://download.postgresql.org/pub/repos/yum/9.6/redhat/rhel-8-x86_64/" || r.GPGKey != "" {
		t.Errorf("pgdg96 must have no key (unsigned builds): %+v", r)
	}

	if k := pgdgRPMKey(target{"el7", "x86_64"}, "15"); k != pgdgKeys+"PGDG-RPM-GPG-KEY-RHEL7" {
		t.Errorf("el7 key %q", k)
	}
	if k := pgdgRPMKey(target{"el9", "aarch64"}, "17"); !strings.HasPrefix(k, pgdgKeys+"PGDG-RPM-GPG-KEY-AARCH64-RHEL ") {
		t.Errorf("aarch64 key %q", k)
	}

	repos, _ = pgdgRPM(nil, target{"sles15", "x86_64"})
	if len(repos) != len(pgMajors) {
		t.Fatalf("sles15: want one zypper repository per major, got %d", len(repos))
	}
	if r := repos[2]; r.Name != "pgdg17" || r.BaseURL != "https://download.postgresql.org/pub/repos/zypp/17/suse/sles-15-x86_64/" || r.GPGKey != pgdgSLESKey || r.Module != "" {
		t.Errorf("sles15 pgdg17: %+v", r)
	}
}

func TestSourceAppliesTo(t *testing.T) {
	rpm := rpmSrc(nil, rules{})
	if !rpm.appliesTo(target{"el9", "x86_64"}) || rpm.appliesTo(target{"sles15", "x86_64"}) || rpm.appliesTo(target{"jammy", "x86_64"}) {
		t.Error("an rpm source is EL only by default")
	}
	if !suseToo(rpm).appliesTo(target{"sles15", "x86_64"}) {
		t.Error("suseToo must add SUSE")
	}
	if debSrc(nil, rules{}).appliesTo(target{"sles15", "x86_64"}) {
		t.Error("deb source on sles15")
	}
}

func TestParseDirListing(t *testing.T) {
	html := `<a href="../">../</a>
<a href="rhel7-amd64/">rhel7-amd64/</a>
<a href="rhel8-aarch64/">rhel8-aarch64/</a>
<a href="sha256sums.txt">sha256sums.txt</a>
<a href="?C=N;O=D">Name</a>`
	got := parseDirListing([]byte(html))
	if !reflect.DeepEqual(got, map[string]bool{"rhel7-amd64": true, "rhel8-aarch64": true}) {
		t.Errorf("got %v", got)
	}
}

func TestListedAndMariaDBRepos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/yum/":
			w.Write([]byte(`<a href="rhel7-amd64/">x</a> <a href="rhel8-amd64/">x</a>`))
		case "/empty/":
			w.Write([]byte(`nothing here`))
		case "/broken/":
			w.WriteHeader(http.StatusBadRequest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := newGenerator(newFetcher("", 0, 2), nil, false)
	for _, tt := range []struct {
		dir, name string
		want      bool
	}{
		{"/yum/", "rhel8-amd64", true},
		{"/yum/", "rhel9-amd64", false},
		{"/missing/", "rhel8-amd64", false}, // no listing: not built
		{"/empty/", "rhel8-amd64", true},    // unreadable listing: try the repository
		{"/broken/", "rhel8-amd64", true},
	} {
		if got := g.listed(srv.URL+tt.dir, tt.name); got != tt.want {
			t.Errorf("listed(%s, %s) = %v, want %v", tt.dir, tt.name, got, tt.want)
		}
	}
}

func TestLegacyPSMDBRules(t *testing.T) {
	const xml = `<metadata>
<package type="rpm"><name>Percona-Server-MongoDB-34-server</name><arch>x86_64</arch><version epoch="0" ver="3.4.10" rel="2.10.el7"/></package>
<package type="rpm"><name>Percona-Server-MongoDB-34-mongos</name><arch>x86_64</arch><version epoch="0" ver="3.4.10" rel="2.10.el7"/></package>
<package type="rpm"><name>Percona-Server-MongoDB-34-tools</name><arch>x86_64</arch><version epoch="0" ver="3.4.9" rel="2.9.el7"/></package>
<package type="rpm"><name>Percona-Server-MongoDB-server</name><arch>x86_64</arch><version epoch="0" ver="3.0.15" rel="1.10.el7"/></package>
<package type="rpm"><name>Percona-Server-MongoDB-mongos</name><arch>x86_64</arch><version epoch="0" ver="3.0.15" rel="1.10.el7"/></package>
</metadata>`
	ix, err := parsePrimary(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	var pr *product
	for i := range products {
		if products[i].Keyword == "percona-server-mongodb" {
			pr = &products[i]
		}
	}
	src := pr.Sources[1]
	rels := buildReleases(pr, src, catalog.Repo{Kind: "rpm"}, ix, target{"el7", "x86_64"})
	sort.Slice(rels, func(i, j int) bool { return rels[i].Version > rels[j].Version })
	if len(rels) != 2 {
		t.Fatalf("want 3.4 and 3.0, got %+v", rels)
	}
	want := []string{
		"Percona-Server-MongoDB-34-server-3.4.10-2.10.el7.x86_64",
		"Percona-Server-MongoDB-34-mongos-3.4.10-2.10.el7.x86_64",
		"Percona-Server-MongoDB-34-tools-3.4.9-2.9.el7.x86_64",
	}
	if rels[0].Version != "3.4.10-2" || rels[0].Series != "3.4" || !reflect.DeepEqual(rels[0].Packages, want) {
		t.Errorf("3.4: %+v", rels[0])
	}
	if rels[1].Version != "3.0.15-1" || rels[1].Packages[1] != "Percona-Server-MongoDB-mongos-3.0.15-1.10.el7.x86_64" {
		t.Errorf("3.0: %+v", rels[1])
	}
}

func TestPostgreSQLDebOldMajors(t *testing.T) {
	const txt = `Package: postgresql-9.6
Architecture: amd64
Version: 9.6.24-9.pgdg120+1

Package: postgresql-client-9.6
Architecture: amd64
Version: 9.6.24-9.pgdg120+1

Package: postgresql-17
Architecture: amd64
Version: 17.2-1.pgdg120+1

Package: postgresql-client-17
Architecture: amd64
Version: 17.2-1.pgdg120+1
`
	ix, err := parsePackages(strings.NewReader(txt))
	if err != nil {
		t.Fatal(err)
	}
	var pr *product
	for i := range products {
		if products[i].Keyword == "postgresql" {
			pr = &products[i]
		}
	}
	rels := buildReleases(pr, pr.Sources[1], catalog.Repo{Kind: "deb"}, ix, target{"bookworm", "x86_64"})
	got := map[string]string{}
	for _, r := range rels {
		got[r.Version] = r.Series
	}
	if !reflect.DeepEqual(got, map[string]string{"9.6.24-9": "9.6", "17.2-1": "17"}) {
		t.Errorf("got %v", got)
	}
}

func TestLatestOneOf(t *testing.T) {
	const xml = `<metadata>
<package type="rpm"><name>MariaDB-server</name><arch>x86_64</arch><version epoch="0" ver="10.4.1" rel="1.el7.centos"/></package>
<package type="rpm"><name>galera</name><arch>x86_64</arch><version epoch="0" ver="25.3.24" rel="1.el7.centos"/></package>
<package type="rpm"><name>galera-4</name><arch>x86_64</arch><version epoch="0" ver="26.4.0" rel="1.el7.centos"/></package>
</metadata>`
	ix, err := parsePrimary(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	pr := &product{Keyword: "mariadb", Series: seriesN(2)}
	src := rpmSrc(nil, rules{Anchor: re(`^MariaDB-server$`), LatestOneOf: []string{"galera-4", "galera"}})
	rels := buildReleases(pr, src, catalog.Repo{Kind: "rpm"}, ix, target{"el7", "x86_64"})
	if len(rels) != 1 || !reflect.DeepEqual(rels[0].Packages, []string{"MariaDB-server-10.4.1-1.el7.centos.x86_64", "galera-4-26.4.0-1.el7.centos.x86_64"}) {
		t.Errorf("want galera-4 only: %+v", rels)
	}
	delete(ix, "galera-4")
	rels = buildReleases(pr, src, catalog.Repo{Kind: "rpm"}, ix, target{"el7", "x86_64"})
	if len(rels) != 1 || rels[0].Packages[1] != "galera-25.3.24-1.el7.centos.x86_64" {
		t.Errorf("want galera when galera-4 is absent: %+v", rels)
	}
}

func TestParseAlisqlReleases(t *testing.T) {
	body := `[{"tag_name":"AliSQL-8.0.44-3","assets":[
	 {"name":"alisql-8.0.44-3-linux-glibc2.17-aarch64.tar.xz","browser_download_url":"https://example.com/a.tar.xz"},
	 {"name":"alisql-8.0.44-3-linux-glibc2.17-x86_64.tar.xz","browser_download_url":"https://example.com/x.tar.xz"}]},
	 {"tag_name":"AliSQL-8.0.44-1","assets":[
	 {"name":"alisql-8.0.44-1.el8.x86_64.rpm","browser_download_url":"https://example.com/r.rpm"},
	 {"name":"alisql-8.0.44-1-linux-glibc2.17-x86_64.tar.xz","browser_download_url":"https://example.com/x1.tar.xz"}]},
	 {"tag_name":"AliSQL-5.6.32-9","assets":[]},
	 {"tag_name":"draft","draft":true,"assets":[
	 {"name":"alisql-8.0.45-1-linux-glibc2.17-x86_64.tar.xz","browser_download_url":"https://example.com/d.tar.xz"}]}]`
	rels, err := parseAlisqlReleases([]byte(body), target{OS: "el8", Arch: "x86_64"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 2 {
		t.Fatalf("got %d releases, want 2: %+v", len(rels), rels)
	}
	r := rels[0]
	if r.Version != "8.0.44-3" || r.Series != "8.0" || r.OS != "el8" || r.Repo.Kind != "tarball" ||
		r.Repo.BaseURL != "https://example.com/x.tar.xz" || r.Packages[0] != "alisql-8.0.44-3-linux-glibc2.17-x86_64" {
		t.Errorf("unexpected release %+v", r)
	}
	if rels, _ := alisqlReleases(nil, target{OS: "noble", Arch: "x86_64"}); rels != nil {
		t.Error("alisql tarballs need OpenSSL 1.0, which noble lacks")
	}
	if !(source{}).appliesTo(target{OS: "el9"}) || (source{}).appliesTo(target{OS: "sles15"}) {
		t.Error("a release source applies to every OS but sles15")
	}
}

// The nightly catalogue of 2026-12-28 lost PostgreSQL 14 on EL: its
// archive has rhel-8.10-x86_64 and rhel-9.9-x86_64, no rhel-8-x86_64.
func TestPgdgArchiveDir(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/14/redhat/":
			w.Write([]byte(`<a href="rhel-8.9-x86_64/">x</a> <a href="rhel-8.10-x86_64/">x</a> <a href="rhel-9.9-x86_64/">x</a> <a href="rhel-9.10-aarch64/">x</a>`))
		case "/13/redhat/":
			w.Write([]byte(`<a href="rhel-8-x86_64/">x</a> <a href="rhel-8.10-x86_64/">x</a>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := pgdgArchive
	pgdgArchive = srv.URL + "/"
	defer func() { pgdgArchive = old }()
	g := newGenerator(newFetcher("", 0, 2), nil, false)
	for _, tt := range []struct{ major, el, arch, want string }{
		{"14", "8", "x86_64", "rhel-8.10-x86_64"},
		{"14", "9", "x86_64", "rhel-9.9-x86_64"},
		{"14", "9", "aarch64", "rhel-9.10-aarch64"},
		{"14", "10", "x86_64", "rhel-10-x86_64"},
		{"13", "8", "x86_64", "rhel-8-x86_64"},
		{"12", "8", "x86_64", "rhel-8-x86_64"}, // no listing
	} {
		if got := g.pgdgArchiveDir(tt.major, tt.el, tt.arch); got != tt.want {
			t.Errorf("pgdgArchiveDir(%s, el%s, %s) = %s, want %s", tt.major, tt.el, tt.arch, got, tt.want)
		}
	}
}

package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// osDef describes a node OS: its package format and how vendors name it.
type osDef struct {
	Kind     string // rpm or deb
	Major    string // EL or SLES major version
	Codename string // Debian or Ubuntu codename
	Distro   string // debian, ubuntu or sles; "" for EL
}

// suse reports SUSE Linux Enterprise: rpm packages, installed by zypper.
// Only sources marked SUSE are read for it.
func (o osDef) suse() bool { return o.Distro == "sles" }

var osDefs = map[string]osDef{
	"el7":      {Kind: "rpm", Major: "7"},
	"el8":      {Kind: "rpm", Major: "8"},
	"el9":      {Kind: "rpm", Major: "9"},
	"el10":     {Kind: "rpm", Major: "10"},
	"focal":    {Kind: "deb", Codename: "focal", Distro: "ubuntu"},
	"jammy":    {Kind: "deb", Codename: "jammy", Distro: "ubuntu"},
	"noble":    {Kind: "deb", Codename: "noble", Distro: "ubuntu"},
	"bookworm": {Kind: "deb", Codename: "bookworm", Distro: "debian"},
	"sles15":   {Kind: "rpm", Major: "15", Distro: "sles"},
}

// osOrder is the default OS list, in priority order.
var osOrder = []string{"el8", "el9", "el10", "el7", "jammy", "noble", "bookworm", "focal", "sles15"}

var archOrder = []string{"x86_64", "aarch64"}

func debArch(arch string) string {
	if arch == "aarch64" {
		return "arm64"
	}
	return "amd64"
}

// target is one OS and architecture.
type target struct{ OS, Arch string }

// rules say which packages make one release. Names may use {1}, the first
// capture group of Anchor.
type rules struct {
	Anchor   *regexp.Regexp // the main package; one release per version of it
	With     []string       // required, same version as the anchor
	Optional []string       // same version as the anchor, when present
	Nearest  []string       // same version, else the newest older one
	Latest   []string       // newest in the repository
	// LatestOneOf adds the newest build of the first of these names the
	// repository has, for packages renamed between series (galera-4 and
	// galera), which must not be installed together.
	LatestOneOf []string
	Extras      map[string][]string
}

// source is one way to find releases of a product: a set of repositories
// of one package format and the package rules that apply to them.
type source struct {
	Kind  string
	Repos func(g *generator, t target) ([]catalog.Repo, error)
	Rules rules
	// SUSE makes an rpm source apply to SUSE targets too. Most vendors
	// publish no SUSE repositories, so rpm sources are EL only by default.
	SUSE bool
	// Releases, when set, lists the releases of a target directly, for
	// vendors that publish tarballs instead of a package repository.
	// Kind "" makes the source apply to every OS but SUSE.
	Releases func(g *generator, t target) ([]catalog.Release, error)
}

// appliesTo reports whether the source is read for target t.
func (s source) appliesTo(t target) bool {
	o := osDefs[t.OS]
	if s.Kind == "" {
		return !o.suse()
	}
	return o.Kind == s.Kind && (!o.suse() || s.SUSE)
}

type product struct {
	Keyword string
	Display string
	Series  func(version string) string
	Sources []source
	// PlainVersion uses the upstream version without the package build
	// number, for vendors whose versions already have four parts
	// (ClickHouse 26.8.2.29).
	PlainVersion bool
}

// seriesN keeps the first n dot-separated parts of the version before any
// "-": seriesN(2)("8.4.3-3") is "8.4".
func seriesN(n int) func(string) string {
	return func(v string) string {
		v, _, _ = strings.Cut(v, "-")
		parts := strings.Split(v, ".")
		if len(parts) > n {
			parts = parts[:n]
		}
		return strings.Join(parts, ".")
	}
}

// pgSeries is the major version: "17" for 17.2, "9.6" for 9.6.24 and
// "8.4" for 8.4.22. Before 10, a major had two parts.
func pgSeries(v string) string {
	if atoiSafe(v) < 10 {
		return seriesN(2)(v)
	}
	return seriesN(1)(v)
}

const (
	perconaKey  = "https://repo.percona.com/yum/PERCONA-PACKAGING-KEY"
	pgdgKeys    = "https://download.postgresql.org/pub/repos/yum/keys/"
	pgdgSLESKey = "https://download.postgresql.org/pub/repos/zypp/keys/PGDG-RPM-GPG-KEY-SLES15"
	pgdgDebKey  = "https://www.postgresql.org/media/keys/ACCC4CF8.asc"
	mysqlKey    = "https://repo.mysql.com/RPM-GPG-KEY-mysql-2025"
	mariadbKey  = "https://supplychain.mariadb.com/MariaDB-Server-GPG-KEY"
	// mariadbRPMKey adds the 2010 key file, which also holds the key that
	// signed rpm builds until 2021 (1BB943DB: 10.1 to 10.4, early 10.5
	// and 10.6). Deb repositories are all signed with the newer key.
	mariadbRPMKey = mariadbKey + " https://yum.mariadb.org/RPM-GPG-KEY-MariaDB_2010"
	clickhouseKey = "https://packages.clickhouse.com/rpm/stable/repodata/repomd.xml.key"
)

// el8Module returns module on el8, where AppStream module streams shadow
// vendor packages of the same name, and "" elsewhere.
func el8Module(t target, module string) string {
	if t.OS == "el8" {
		return module
	}
	return ""
}

// perconaRepos returns repo.percona.com repositories, named as
// percona-release names them.
func perconaRepos(module string, names ...string) func(*generator, target) ([]catalog.Repo, error) {
	return func(_ *generator, t target) ([]catalog.Repo, error) {
		o := osDefs[t.OS]
		var out []catalog.Repo
		for _, n := range names {
			r := catalog.Repo{Name: n + "-release", GPGKey: perconaKey}
			if o.Kind == "rpm" {
				r.Kind = "rpm"
				r.BaseURL = fmt.Sprintf("https://repo.percona.com/%s/yum/release/%s/RPMS/%s/", n, o.Major, t.Arch)
				r.Module = el8Module(t, module)
			} else {
				r.Kind = "deb"
				r.BaseURL = "https://repo.percona.com/" + n + "/apt"
				r.Suite = o.Codename
				r.Comps = "main"
			}
			out = append(out, r)
		}
		return out, nil
	}
}

func rpmSrc(repos func(*generator, target) ([]catalog.Repo, error), r rules) source {
	return source{Kind: "rpm", Repos: repos, Rules: r}
}

// suseToo marks an rpm source as published for SUSE too.
func suseToo(s source) source {
	s.SUSE = true
	return s
}

func debSrc(repos func(*generator, target) ([]catalog.Repo, error), r rules) source {
	return source{Kind: "deb", Repos: repos, Rules: r}
}

func re(s string) *regexp.Regexp { return regexp.MustCompile(s) }

// pgMajors are the PGDG majors scanned on rpm platforms, newest first.
// anydbver offers 9.5 and later on el7 and 9.6 and later on el8.
var pgMajors = []string{"19", "18", "17", "16", "15", "14", "13", "12", "11", "10", "9.6", "9.5"}

// pgdgRPMKey returns the keys PGDG signs a major's rpm packages with on
// one platform, separated by spaces (dnf takes a list). PGDG signs el7 and
// aarch64 builds with their own keys, and older aarch64 builds of 11 with
// keys it has since replaced. Builds of 10 and older are unsigned, or
// signed with a key PGDG no longer publishes, so they get no key and the
// repository is used without a signature check.
func pgdgRPMKey(t target, major string) string {
	if atoiSafe(major) < 11 {
		return ""
	}
	el7 := osDefs[t.OS].Major == "7"
	switch {
	case t.Arch == "aarch64" && el7:
		return pgdgKeys + "PGDG-RPM-GPG-KEY-AARCH64-RHEL7 " + pgdgKeys + "RPM-GPG-KEY-PGDG-AARCH64-RHEL7"
	case t.Arch == "aarch64":
		return pgdgKeys + "PGDG-RPM-GPG-KEY-AARCH64-RHEL " + pgdgKeys + "RPM-GPG-KEY-PGDG-AARCH64-RHEL8"
	case el7:
		return pgdgKeys + "PGDG-RPM-GPG-KEY-RHEL7"
	}
	return pgdgKeys + "PGDG-RPM-GPG-KEY-RHEL"
}

// pgdgRPM returns, for every major, the live PGDG repository and then its
// archive. PGDG removes a major from download.postgresql.org once it is
// end of life (the live URL answers 410) and keeps it, with every older
// build, on yum-archive.postgresql.org. SUSE targets read the PGDG zypper
// repositories, which have no archive.
func pgdgRPM(g *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, m := range g.pgMajors() {
		name := "pgdg" + strings.ReplaceAll(m, ".", "")
		if o.suse() {
			out = append(out, catalog.Repo{
				Kind:    "rpm",
				Name:    name,
				BaseURL: fmt.Sprintf("https://download.postgresql.org/pub/repos/zypp/%s/suse/sles-%s-%s/", m, o.Major, t.Arch),
				GPGKey:  pgdgSLESKey,
			})
			continue
		}
		key := pgdgRPMKey(t, m)
		out = append(out,
			catalog.Repo{
				Kind:    "rpm",
				Name:    name,
				BaseURL: fmt.Sprintf("https://download.postgresql.org/pub/repos/yum/%s/redhat/rhel-%s-%s/", m, o.Major, t.Arch),
				GPGKey:  key,
				Module:  el8Module(t, "postgresql"),
			},
			catalog.Repo{
				Kind:    "rpm",
				Name:    name + "-archive",
				BaseURL: pgdgArchive + m + "/redhat/" + g.pgdgArchiveDir(m, o.Major, t.Arch) + "/",
				GPGKey:  key,
				Module:  el8Module(t, "postgresql"),
			})
	}
	return out, nil
}

// pgdgArchive is where PGDG keeps the majors past end of life.
var pgdgArchive = "https://yum-archive.postgresql.org/"

var rhelDir = regexp.MustCompile(`^rhel-(\d+)(?:\.(\d+))?-(\w+)$`)

// pgdgArchiveDir names the archive directory of a major for an EL release.
// It is rhel-8-x86_64, but PostgreSQL 14, archived in December 2026, came
// with rhel-8.10-x86_64 and rhel-9.9-x86_64 only: then the newest minor
// release is taken.
func (g *generator) pgdgArchiveDir(major, el, arch string) string {
	want := "rhel-" + el + "-" + arch
	if g == nil {
		return want
	}
	dirs, err := g.listing(pgdgArchive+major+"/redhat/", hrefAnyDir)
	if err != nil {
		return want
	}
	best, bestMinor := "", -1
	for _, d := range dirs {
		if d == want {
			return want
		}
		m := rhelDir.FindStringSubmatch(d)
		if m == nil || m[1] != el || m[3] != arch || m[2] == "" {
			continue
		}
		if n := atoiSafe(m[2]); n > bestMinor {
			best, bestMinor = d, n
		}
	}
	if best == "" {
		return want
	}
	return best
}

// pgdgCommonRPM returns PGDG's repository of tools shared by every major
// (Barman, pgBackRest, Patroni builds of PGDG).
func pgdgCommonRPM(g *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	if o.suse() {
		return nil, nil
	}
	return []catalog.Repo{{
		Kind:    "rpm",
		Name:    "pgdg-common",
		BaseURL: fmt.Sprintf("https://download.postgresql.org/pub/repos/yum/common/redhat/rhel-%s-%s/", o.Major, t.Arch),
		GPGKey:  pgdgRPMKey(t, "17"),
	}}, nil
}

// pgdgDeb returns the live PGDG apt repository, then the archive that
// keeps every older build. A release from the archive needs both enabled.
func pgdgDeb(_ *generator, t target) ([]catalog.Repo, error) {
	c := osDefs[t.OS].Codename
	return []catalog.Repo{
		{Kind: "deb", Name: "pgdg", BaseURL: "https://apt.postgresql.org/pub/repos/apt", Suite: c + "-pgdg", Comps: "main", GPGKey: pgdgDebKey},
		{Kind: "deb", Name: "pgdg-archive", BaseURL: "https://apt-archive.postgresql.org/pub/repos/apt", Suite: c + "-pgdg-archive", Comps: "main", GPGKey: pgdgDebKey},
	}, nil
}

// mysqlStreams maps the repo.mysql.com path to the yum repo id and the apt
// component of each release stream.
var mysqlStreams = []mysqlStream{
	{"mysql-9.7-community", "mysql-9.7-lts-community", "mysql-9.7-lts"},
	{"mysql-innovation-community", "mysql-innovation-community", "mysql-innovation"},
	{"mysql-8.4-community", "mysql-8.4-lts-community", "mysql-8.4-lts"},
	{"mysql-8.0-community", "mysql80-community", "mysql-8.0"},
	{"mysql-5.7-community", "mysql57-community", "mysql-5.7"},
	{"mysql-5.6-community", "mysql56-community", "mysql-5.6"},
}

func mysqlRepos(g *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, s := range g.mysqlStreams() {
		if o.Kind == "rpm" {
			out = append(out, catalog.Repo{
				Kind:    "rpm",
				Name:    s.id,
				BaseURL: fmt.Sprintf("https://repo.mysql.com/yum/%s/el/%s/%s/", s.path, o.Major, t.Arch),
				GPGKey:  mysqlKey,
				Module:  el8Module(t, "mysql"),
			})
		} else {
			out = append(out, catalog.Repo{
				Kind: "deb", Name: s.comp, BaseURL: "https://repo.mysql.com/apt/" + o.Distro,
				Suite: o.Codename, Comps: s.comp, GPGKey: mysqlKey,
			})
		}
	}
	return out, nil
}

// mongoKey returns the signing key of a MongoDB series. Rapid releases are
// signed with the key of their major's first series, and from 9 on the key
// is named after the major alone (server-9.asc).
func mongoKey(series string) string {
	major, _, _ := strings.Cut(series, ".")
	name := series
	switch {
	case atoiSafe(major) >= 9:
		name = major
	case atoiSafe(major) == 8:
		name = "8.0"
	}
	return "https://pgp.mongodb.com/server-" + name + ".asc"
}

func atoiSafe(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

var mongoSeries = []string{"9.0", "8.3", "8.2", "8.0", "7.0", "6.0", "5.0", "4.4"}

func mongoRepos(g *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, s := range g.mongoSeries() {
		r := catalog.Repo{Name: "mongodb-org-" + s, GPGKey: mongoKey(s)}
		if o.Kind == "rpm" {
			r.Kind = "rpm"
			r.BaseURL = fmt.Sprintf("https://repo.mongodb.org/yum/redhat/%s/mongodb-org/%s/%s/", o.Major, s, t.Arch)
		} else {
			r.Kind = "deb"
			r.BaseURL = "https://repo.mongodb.org/apt/" + o.Distro
			r.Suite = o.Codename + "/mongodb-org/" + s
			r.Comps = "main"
			if o.Distro == "ubuntu" {
				r.Comps = "multiverse"
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// mariadbRepos lists archive.mariadb.org, which keeps one repository per
// MariaDB version, and returns those of the scanned series that exist for
// the target. The directory listings of a version say which platforms it
// was built for, so absent ones cost no request.
func mariadbRepos(g *generator, t target) ([]catalog.Repo, error) {
	versions, err := g.mariadbVersions()
	if err != nil {
		return nil, err
	}
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, v := range versions {
		base := "https://archive.mariadb.org/mariadb-" + v
		if o.Kind == "rpm" {
			arch := "amd64"
			if t.Arch == "aarch64" {
				arch = "aarch64"
			}
			dir := fmt.Sprintf("rhel%s-%s", o.Major, arch)
			if !g.listed(base+"/yum/", dir) {
				continue
			}
			out = append(out, catalog.Repo{
				Kind: "rpm", Name: "mariadb", GPGKey: mariadbRPMKey,
				BaseURL: base + "/yum/" + dir + "/",
				Module:  el8Module(t, "mariadb"),
			})
		} else {
			if !g.listed(base+"/repo/"+o.Distro+"/dists/", o.Codename) {
				continue
			}
			out = append(out, catalog.Repo{
				Kind: "deb", Name: "mariadb", GPGKey: mariadbKey,
				BaseURL: base + "/repo/" + o.Distro, Suite: o.Codename, Comps: "main",
			})
		}
	}
	return out, nil
}

func clickhouseRepos(_ *generator, t target) ([]catalog.Repo, error) {
	if osDefs[t.OS].Kind == "rpm" {
		return []catalog.Repo{{Kind: "rpm", Name: "clickhouse-stable", BaseURL: "https://packages.clickhouse.com/rpm/stable/", GPGKey: clickhouseKey}}, nil
	}
	return []catalog.Repo{{Kind: "deb", Name: "clickhouse-stable", BaseURL: "https://packages.clickhouse.com/deb", Suite: "stable", Comps: "main", GPGKey: clickhouseKey}}, nil
}

// products is every product the generator knows, in priority order.
var products = []product{
	{
		Keyword: "percona-server", Display: "Percona Server for MySQL", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaSeriesRepos("mysql", `^ps-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "ps-97-lts", "ps-84-lts", "ps-8x-innovation", "ps-80"), rules{
				Anchor:   re(`^percona-server-server$`),
				With:     []string{"percona-server-client", "percona-server-shared"},
				Optional: []string{"percona-icu-data-files", "percona-server-shared-compat"},
				Extras: map[string][]string{
					"rocksdb":      {"percona-server-rocksdb"},
					"mysql-router": {"percona-mysql-router"},
					"mysql-shell":  {"percona-mysql-shell"},
				},
			}),
			// 5.7 and older; the original "percona" repository keeps 5.5.
			rpmSrc(perconaRepos("mysql", "ps-57", "ps-56", "percona"), rules{
				Anchor:   re(`^Percona-Server-server-(\d+)$`),
				With:     []string{"Percona-Server-client-{1}", "Percona-Server-shared-{1}"},
				Optional: []string{"Percona-Server-shared-compat-{1}"},
				Extras:   map[string][]string{"rocksdb": {"Percona-Server-rocksdb-{1}"}},
			}),
			debSrc(perconaSeriesRepos("", `^ps-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "ps-97-lts", "ps-84-lts", "ps-8x-innovation", "ps-80"), rules{
				Anchor: re(`^percona-server-server$`),
				With:   []string{"percona-server-client", "percona-server-common"},
				Extras: map[string][]string{
					"rocksdb":      {"percona-server-rocksdb"},
					"mysql-router": {"percona-mysql-router"},
					"mysql-shell":  {"percona-mysql-shell"},
				},
			}),
		},
	},
	{
		Keyword: "percona-xtradb-cluster", Display: "Percona XtraDB Cluster", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaSeriesRepos("mysql", `^pxc-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "pxc-97-lts", "pxc-84-lts", "pxc-80"), rules{
				Anchor:   re(`^percona-xtradb-cluster-server$`),
				With:     []string{"percona-xtradb-cluster-client", "percona-xtradb-cluster-shared"},
				Optional: []string{"percona-xtradb-cluster-icu-data-files", "percona-xtradb-cluster-shared-compat"},
				Extras: map[string][]string{
					"garbd":        {"percona-xtradb-cluster-garbd"},
					"mysql-router": {"percona-xtradb-cluster-mysql-router"},
				},
			}),
			rpmSrc(perconaRepos("mysql", "pxc-57", "pxc-56"), rules{
				Anchor: re(`^Percona-XtraDB-Cluster-server-(\d+)$`),
				With:   []string{"Percona-XtraDB-Cluster-client-{1}", "Percona-XtraDB-Cluster-shared-{1}"},
				Extras: map[string][]string{"garbd": {"Percona-XtraDB-Cluster-garbd-{1}"}},
			}),
			debSrc(perconaSeriesRepos("", `^pxc-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "pxc-97-lts", "pxc-84-lts", "pxc-80"), rules{
				Anchor: re(`^percona-xtradb-cluster-server$`),
				With:   []string{"percona-xtradb-cluster-client", "percona-xtradb-cluster-common"},
				Extras: map[string][]string{"garbd": {"percona-xtradb-cluster-garbd"}},
			}),
		},
	},
	{
		Keyword: "percona-server-mongodb", Display: "Percona Server for MongoDB", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaSeriesRepos("", `^psmdb-([4-9]|\d\d)\d$`, "psmdb-83", "psmdb-80", "psmdb-70", "psmdb-60", "psmdb-50", "psmdb-44", "psmdb-42", "psmdb-40"), rules{
				Anchor:   re(`^percona-server-mongodb-server$`),
				With:     []string{"percona-server-mongodb-mongos"},
				Optional: []string{"percona-server-mongodb", "percona-server-mongodb-shell"},
				Nearest:  []string{"percona-server-mongodb-tools"},
				Latest:   []string{"percona-mongodb-mongosh"},
			}),
			// 3.6 and older: one package set per series
			// (Percona-Server-MongoDB-36-server, and no suffix for 3.0).
			// psmdb-36 keeps the last 3.6 builds; the original "percona"
			// repository keeps 3.0 to 3.6.
			rpmSrc(perconaRepos("", "psmdb-36", "percona"), rules{
				Anchor:   re(`^Percona-Server-MongoDB(-\d+)?-server$`),
				With:     []string{"Percona-Server-MongoDB{1}-mongos"},
				Optional: []string{"Percona-Server-MongoDB{1}", "Percona-Server-MongoDB{1}-shell"},
				Nearest:  []string{"Percona-Server-MongoDB{1}-tools"},
			}),
			debSrc(perconaSeriesRepos("", `^psmdb-([4-9]|\d\d)\d$`, "psmdb-83", "psmdb-80", "psmdb-70", "psmdb-60", "psmdb-50", "psmdb-44", "psmdb-42", "psmdb-40"), rules{
				Anchor:   re(`^percona-server-mongodb-server$`),
				With:     []string{"percona-server-mongodb-mongos"},
				Optional: []string{"percona-server-mongodb", "percona-server-mongodb-shell"},
				Latest:   []string{"percona-mongodb-mongosh"},
			}),
		},
	},
	{
		Keyword: "percona-backup-mongodb", Display: "Percona Backup for MongoDB", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaRepos("", "pbm"), rules{Anchor: re(`^percona-backup-mongodb$`)}),
			debSrc(perconaRepos("", "pbm"), rules{Anchor: re(`^percona-backup-mongodb$`)}),
		},
	},
	{
		Keyword: "postgresql", Display: "PostgreSQL", Series: pgSeries,
		Sources: []source{
			suseToo(rpmSrc(pgdgRPM, rules{
				Anchor: re(`^postgresql(\d+)-server$`),
				With:   []string{"postgresql{1}", "postgresql{1}-libs", "postgresql{1}-contrib"},
			})),
			debSrc(pgdgDeb, rules{
				// postgresql-17, and postgresql-9.6 before 10.
				Anchor: re(`^postgresql-(\d+(?:\.\d+)?)$`),
				With:   []string{"postgresql-client-{1}"},
				Latest: []string{"postgresql-common", "postgresql-client-common"},
			}),
		},
	},
	{
		Keyword: "percona-postgresql", Display: "Percona Distribution for PostgreSQL", Series: pgSeries,
		Sources: []source{
			rpmSrc(perconaSeriesRepos("postgresql", `^ppg-\d+$`, "ppg-19", "ppg-18", "ppg-17", "ppg-16", "ppg-15", "ppg-14", "ppg-13", "ppg-12", "ppg-11"), rules{
				Anchor: re(`^percona-postgresql(\d+)-server$`),
				With:   []string{"percona-postgresql{1}", "percona-postgresql{1}-libs", "percona-postgresql{1}-contrib"},
			}),
			debSrc(perconaSeriesRepos("", `^ppg-\d+$`, "ppg-19", "ppg-18", "ppg-17", "ppg-16", "ppg-15", "ppg-14", "ppg-13", "ppg-12", "ppg-11"), rules{
				Anchor: re(`^percona-postgresql-(\d+)$`),
				With:   []string{"percona-postgresql-client-{1}"},
				Latest: []string{"percona-postgresql-common", "percona-postgresql-client-common"},
			}),
		},
	},
	{
		Keyword: "mysql", Display: "MySQL Server", Series: seriesN(2),
		Sources: []source{
			rpmSrc(mysqlRepos, rules{
				Anchor:   re(`^mysql-community-server$`),
				With:     []string{"mysql-community-client", "mysql-community-common", "mysql-community-libs"},
				Optional: []string{"mysql-community-client-plugins", "mysql-community-icu-data-files"},
				Extras:   map[string][]string{"mysql-router": {"mysql-router-community"}},
			}),
			debSrc(mysqlRepos, rules{
				Anchor: re(`^mysql-community-server$`),
				With:   []string{"mysql-community-client", "mysql-common"},
				Extras: map[string][]string{"mysql-router": {"mysql-router-community"}},
			}),
		},
	},
	{
		Keyword: "mongodb", Display: "MongoDB Community", Series: seriesN(2),
		Sources: []source{
			rpmSrc(mongoRepos, rules{
				Anchor:   re(`^mongodb-org-server$`),
				With:     []string{"mongodb-org-mongos"},
				Optional: []string{"mongodb-org", "mongodb-org-database", "mongodb-org-tools", "mongodb-org-database-tools-extra", "mongodb-org-shell"},
				Latest:   []string{"mongodb-mongosh", "mongodb-database-tools"},
			}),
			debSrc(mongoRepos, rules{
				Anchor:   re(`^mongodb-org-server$`),
				With:     []string{"mongodb-org-mongos"},
				Optional: []string{"mongodb-org", "mongodb-org-database", "mongodb-org-tools", "mongodb-org-database-tools-extra", "mongodb-org-shell"},
				Latest:   []string{"mongodb-mongosh", "mongodb-database-tools"},
			}),
		},
	},
	{
		Keyword: "mariadb", Display: "MariaDB", Series: seriesN(2),
		Sources: []source{
			// galera-4 from 10.4 on, galera (3) before.
			rpmSrc(mariadbRepos, rules{
				Anchor:      re(`^MariaDB-server$`),
				With:        []string{"MariaDB-client", "MariaDB-common", "MariaDB-shared"},
				LatestOneOf: []string{"galera-4", "galera"},
			}),
			debSrc(mariadbRepos, rules{
				Anchor:      re(`^mariadb-server$`),
				With:        []string{"mariadb-client"},
				LatestOneOf: []string{"galera-4", "galera-3"},
			}),
		},
	},
	{
		Keyword: "clickhouse", Display: "ClickHouse", Series: seriesN(2), PlainVersion: true,
		Sources: []source{
			rpmSrc(clickhouseRepos, rules{
				Anchor: re(`^clickhouse-server$`),
				With:   []string{"clickhouse-client", "clickhouse-common-static"},
			}),
			debSrc(clickhouseRepos, rules{
				Anchor: re(`^clickhouse-server$`),
				With:   []string{"clickhouse-client", "clickhouse-common-static"},
			}),
		},
	},
	{
		// AliSQL publishes generic Linux tarballs (glibc 2.17) as GitHub
		// release assets, which run on every supported OS.
		Keyword: "alisql", Display: "AliSQL", Series: seriesN(2),
		Sources: []source{{Releases: alisqlReleases}},
	},
	{
		Keyword: "percona-xtrabackup", Display: "Percona XtraBackup", Series: seriesN(2),
		Sources: []source{
			// percona-xtrabackup with no suffix is 2.2 and 2.3, in the
			// original "percona" repository.
			rpmSrc(perconaSeriesRepos("", `^pxb-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "pxb-97-lts", "pxb-84-lts", "pxb-8x-innovation", "pxb-80", "pxb-24", "percona"), rules{Anchor: re(`^percona-xtrabackup(-\d+)?$`)}),
			debSrc(perconaSeriesRepos("", `^pxb-(\d{2,3}-lts|\d{1,2}x-innovation)$`, "pxb-97-lts", "pxb-84-lts", "pxb-8x-innovation", "pxb-80", "pxb-24"), rules{Anchor: re(`^percona-xtrabackup-(\d+)$`)}),
		},
	},
	{
		Keyword: "pmm-client", Display: "PMM Client", Series: seriesN(1),
		Sources: []source{
			// PMM 1 clients are in the original "percona" repository.
			rpmSrc(perconaRepos("", "pmm3-client", "pmm2-client", "percona"), rules{Anchor: re(`^pmm2?-client$`)}),
			debSrc(perconaRepos("", "pmm3-client", "pmm2-client"), rules{Anchor: re(`^pmm2?-client$`)}),
		},
	},
	{
		Keyword: "percona-proxysql", Display: "Percona ProxySQL", Series: seriesN(1),
		Sources: []source{
			// ProxySQL 1.x is in the original "percona" repository.
			rpmSrc(perconaRepos("", "proxysql", "percona"), rules{Anchor: re(`^proxysql\d*$`)}),
			debSrc(perconaRepos("", "proxysql"), rules{Anchor: re(`^proxysql\d*$`)}),
		},
	},
	{
		Keyword: "percona-orchestrator", Display: "Percona Orchestrator", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaSeriesRepos("", `^pdps-\d\d-lts$`, "pdps-8.0", "pdps-84-lts", "pdps-97-lts"), rules{
				Anchor: re(`^percona-orchestrator$`),
				With:   []string{"percona-orchestrator-cli", "percona-orchestrator-client"},
			}),
			debSrc(perconaSeriesRepos("", `^pdps-\d\d-lts$`, "pdps-8.0", "pdps-84-lts", "pdps-97-lts"), rules{
				Anchor: re(`^percona-orchestrator$`),
				With:   []string{"percona-orchestrator-cli", "percona-orchestrator-client"},
			}),
		},
	},
	{
		Keyword: "percona-haproxy", Display: "Percona HAProxy", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaSeriesRepos("", `^pdpxc-\d\d-lts$`, "pdpxc-97-lts", "pdpxc-84-lts", "pdpxc-8.0"), rules{Anchor: re(`^percona-haproxy$`)}),
			debSrc(perconaSeriesRepos("", `^pdpxc-\d\d-lts$`, "pdpxc-97-lts", "pdpxc-84-lts", "pdpxc-8.0"), rules{Anchor: re(`^percona-haproxy$`)}),
		},
	},
	{
		Keyword: "percona-search-mongodb", Display: "Percona Search for MongoDB", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaRepos("", "ps4m"), rules{Anchor: re(`^percona-search-mongodb$`)}),
			debSrc(perconaRepos("", "ps4m"), rules{Anchor: re(`^percona-search-mongodb$`)}),
		},
	},
	// PostgreSQL tools. Percona publishes the same builds in every ppg-N
	// repository; a release names the first one that has it, and the
	// recipes install from the node's own ppg repository when it has the
	// build too.
	pgTool("patroni", "Patroni", "percona-patroni"),
	pgTool("pgbackrest", "pgBackRest", "percona-pgbackrest"),
	pgTool("pgbouncer", "PgBouncer", "percona-pgbouncer"),
	{
		Keyword: "barman", Display: "Barman", Series: seriesN(2),
		Sources: []source{
			rpmSrc(pgdgCommonRPM, rules{Anchor: re(`^barman$`), Optional: []string{"barman-cli", "python3-barman"}}),
			debSrc(pgdgDeb, rules{Anchor: re(`^barman$`), Optional: []string{"barman-cli", "python3-barman"}}),
		},
	},
	{
		Keyword: "sysbench", Display: "Sysbench", Series: seriesN(1),
		Sources: []source{
			// sysbench 0.5 is in the original "percona" repository.
			rpmSrc(perconaRepos("", "sysbench", "percona"), rules{Anchor: re(`^sysbench$`)}),
			debSrc(perconaRepos("", "sysbench"), rules{Anchor: re(`^sysbench$`)}),
		},
	},
}

// pgTool is a PostgreSQL tool Percona packages in the ppg repositories.
func pgTool(keyword, display, pkg string) product {
	repos := perconaSeriesRepos("", `^ppg-\d+$`, "ppg-19", "ppg-18", "ppg-17", "ppg-16", "ppg-15", "ppg-14", "ppg-13", "ppg-12", "ppg-11")
	return product{
		Keyword: keyword, Display: display, Series: seriesN(2),
		Sources: []source{
			rpmSrc(repos, rules{Anchor: re("^" + pkg + "$")}),
			debSrc(repos, rules{Anchor: re("^" + pkg + "$")}),
		},
	}
}

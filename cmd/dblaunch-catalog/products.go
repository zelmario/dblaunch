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
	Major    string // EL major version
	Codename string // Debian or Ubuntu codename
	Distro   string // debian or ubuntu
}

var osDefs = map[string]osDef{
	"el7":      {Kind: "rpm", Major: "7"},
	"el8":      {Kind: "rpm", Major: "8"},
	"el9":      {Kind: "rpm", Major: "9"},
	"el10":     {Kind: "rpm", Major: "10"},
	"focal":    {Kind: "deb", Codename: "focal", Distro: "ubuntu"},
	"jammy":    {Kind: "deb", Codename: "jammy", Distro: "ubuntu"},
	"noble":    {Kind: "deb", Codename: "noble", Distro: "ubuntu"},
	"bookworm": {Kind: "deb", Codename: "bookworm", Distro: "debian"},
}

// osOrder is the default OS list, in priority order.
var osOrder = []string{"el8", "el9", "el10", "el7", "jammy", "noble", "bookworm", "focal"}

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
	Extras   map[string][]string
}

// source is one way to find releases of a product: a set of repositories
// of one package format and the package rules that apply to them.
type source struct {
	Kind  string
	Repos func(g *generator, t target) ([]catalog.Repo, error)
	Rules rules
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

// pgSeries is the major version: "17" for 17.2, "9.6" for 9.6.24.
func pgSeries(v string) string {
	if strings.HasPrefix(v, "9.") {
		return seriesN(2)(v)
	}
	return seriesN(1)(v)
}

const (
	perconaKey    = "https://repo.percona.com/yum/PERCONA-PACKAGING-KEY"
	pgdgRPMKey    = "https://download.postgresql.org/pub/repos/yum/keys/PGDG-RPM-GPG-KEY-RHEL"
	pgdgDebKey    = "https://www.postgresql.org/media/keys/ACCC4CF8.asc"
	mysqlKey      = "https://repo.mysql.com/RPM-GPG-KEY-mysql-2023"
	mariadbKey    = "https://supplychain.mariadb.com/MariaDB-Server-GPG-KEY"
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

func debSrc(repos func(*generator, target) ([]catalog.Repo, error), r rules) source {
	return source{Kind: "deb", Repos: repos, Rules: r}
}

func re(s string) *regexp.Regexp { return regexp.MustCompile(s) }

var pgMajors = []string{"19", "18", "17", "16", "15", "14", "13", "12", "11"}

func pgdgRPM(_ *generator, t target) ([]catalog.Repo, error) {
	var out []catalog.Repo
	for _, m := range pgMajors {
		out = append(out, catalog.Repo{
			Kind:    "rpm",
			Name:    "pgdg" + m,
			BaseURL: fmt.Sprintf("https://download.postgresql.org/pub/repos/yum/%s/redhat/rhel-%s-%s/", m, osDefs[t.OS].Major, t.Arch),
			GPGKey:  pgdgRPMKey,
			Module:  el8Module(t, "postgresql"),
		})
	}
	return out, nil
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
var mysqlStreams = []struct{ path, id, comp string }{
	{"mysql-9.7-community", "mysql-9.7-lts-community", "mysql-9.7-lts"},
	{"mysql-innovation-community", "mysql-innovation-community", "mysql-innovation"},
	{"mysql-8.4-community", "mysql-8.4-lts-community", "mysql-8.4-lts"},
	{"mysql-8.0-community", "mysql80-community", "mysql-8.0"},
	{"mysql-5.7-community", "mysql57-community", "mysql-5.7"},
}

func mysqlRepos(_ *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, s := range mysqlStreams {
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

func mongoRepos(_ *generator, t target) ([]catalog.Repo, error) {
	o := osDefs[t.OS]
	var out []catalog.Repo
	for _, s := range mongoSeries {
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
// MariaDB version, and returns those of the curated, supported series.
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
			out = append(out, catalog.Repo{
				Kind: "rpm", Name: "mariadb", GPGKey: mariadbKey,
				BaseURL: fmt.Sprintf("%s/yum/rhel%s-%s/", base, o.Major, arch),
				Module:  el8Module(t, "mariadb"),
			})
		} else {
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
			rpmSrc(perconaRepos("mysql", "ps-97-lts", "ps-84-lts", "ps-8x-innovation", "ps-80"), rules{
				Anchor:   re(`^percona-server-server$`),
				With:     []string{"percona-server-client", "percona-server-shared"},
				Optional: []string{"percona-icu-data-files", "percona-server-shared-compat"},
				Extras: map[string][]string{
					"rocksdb":      {"percona-server-rocksdb"},
					"mysql-router": {"percona-mysql-router"},
					"mysql-shell":  {"percona-mysql-shell"},
				},
			}),
			rpmSrc(perconaRepos("mysql", "ps-57", "ps-56"), rules{
				Anchor:   re(`^Percona-Server-server-(\d+)$`),
				With:     []string{"Percona-Server-client-{1}", "Percona-Server-shared-{1}"},
				Optional: []string{"Percona-Server-shared-compat-{1}"},
				Extras:   map[string][]string{"rocksdb": {"Percona-Server-rocksdb-{1}"}},
			}),
			debSrc(perconaRepos("", "ps-97-lts", "ps-84-lts", "ps-8x-innovation", "ps-80"), rules{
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
			rpmSrc(perconaRepos("mysql", "pxc-97-lts", "pxc-84-lts", "pxc-80"), rules{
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
			debSrc(perconaRepos("", "pxc-97-lts", "pxc-84-lts", "pxc-80"), rules{
				Anchor: re(`^percona-xtradb-cluster-server$`),
				With:   []string{"percona-xtradb-cluster-client", "percona-xtradb-cluster-common"},
				Extras: map[string][]string{"garbd": {"percona-xtradb-cluster-garbd"}},
			}),
		},
	},
	{
		Keyword: "percona-server-mongodb", Display: "Percona Server for MongoDB", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaRepos("", "psmdb-83", "psmdb-80", "psmdb-70", "psmdb-60", "psmdb-50", "psmdb-44"), rules{
				Anchor:   re(`^percona-server-mongodb-server$`),
				With:     []string{"percona-server-mongodb-mongos"},
				Optional: []string{"percona-server-mongodb", "percona-server-mongodb-shell"},
				Nearest:  []string{"percona-server-mongodb-tools"},
				Latest:   []string{"percona-mongodb-mongosh"},
			}),
			debSrc(perconaRepos("", "psmdb-83", "psmdb-80", "psmdb-70", "psmdb-60", "psmdb-50", "psmdb-44"), rules{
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
			rpmSrc(pgdgRPM, rules{
				Anchor: re(`^postgresql(\d+)-server$`),
				With:   []string{"postgresql{1}", "postgresql{1}-libs", "postgresql{1}-contrib"},
			}),
			debSrc(pgdgDeb, rules{
				Anchor: re(`^postgresql-(\d+)$`),
				With:   []string{"postgresql-client-{1}"},
				Latest: []string{"postgresql-common", "postgresql-client-common"},
			}),
		},
	},
	{
		Keyword: "percona-postgresql", Display: "Percona Distribution for PostgreSQL", Series: pgSeries,
		Sources: []source{
			rpmSrc(perconaRepos("postgresql", "ppg-19", "ppg-18", "ppg-17", "ppg-16", "ppg-15", "ppg-14", "ppg-13", "ppg-12", "ppg-11"), rules{
				Anchor: re(`^percona-postgresql(\d+)-server$`),
				With:   []string{"percona-postgresql{1}", "percona-postgresql{1}-libs", "percona-postgresql{1}-contrib"},
			}),
			debSrc(perconaRepos("", "ppg-19", "ppg-18", "ppg-17", "ppg-16", "ppg-15", "ppg-14", "ppg-13", "ppg-12", "ppg-11"), rules{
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
			rpmSrc(mariadbRepos, rules{
				Anchor: re(`^MariaDB-server$`),
				With:   []string{"MariaDB-client", "MariaDB-common", "MariaDB-shared"},
				Latest: []string{"galera-4"},
			}),
			debSrc(mariadbRepos, rules{
				Anchor: re(`^mariadb-server$`),
				With:   []string{"mariadb-client"},
				Latest: []string{"galera-4"},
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
		Keyword: "percona-xtrabackup", Display: "Percona XtraBackup", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaRepos("", "pxb-97-lts", "pxb-84-lts", "pxb-8x-innovation", "pxb-80", "pxb-24"), rules{Anchor: re(`^percona-xtrabackup-(\d+)$`)}),
			debSrc(perconaRepos("", "pxb-97-lts", "pxb-84-lts", "pxb-8x-innovation", "pxb-80", "pxb-24"), rules{Anchor: re(`^percona-xtrabackup-(\d+)$`)}),
		},
	},
	{
		Keyword: "pmm-client", Display: "PMM Client", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaRepos("", "pmm3-client", "pmm2-client"), rules{Anchor: re(`^pmm2?-client$`)}),
			debSrc(perconaRepos("", "pmm3-client", "pmm2-client"), rules{Anchor: re(`^pmm2?-client$`)}),
		},
	},
	{
		Keyword: "percona-proxysql", Display: "Percona ProxySQL", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaRepos("", "proxysql"), rules{Anchor: re(`^proxysql\d*$`)}),
			debSrc(perconaRepos("", "proxysql"), rules{Anchor: re(`^proxysql\d*$`)}),
		},
	},
	{
		Keyword: "percona-orchestrator", Display: "Percona Orchestrator", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaRepos("", "pdps-8.0", "pdps-84-lts", "pdps-97-lts"), rules{
				Anchor: re(`^percona-orchestrator$`),
				With:   []string{"percona-orchestrator-cli", "percona-orchestrator-client"},
			}),
			debSrc(perconaRepos("", "pdps-8.0", "pdps-84-lts", "pdps-97-lts"), rules{
				Anchor: re(`^percona-orchestrator$`),
				With:   []string{"percona-orchestrator-cli", "percona-orchestrator-client"},
			}),
		},
	},
	{
		Keyword: "percona-haproxy", Display: "Percona HAProxy", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaRepos("", "pdpxc-97-lts", "pdpxc-84-lts", "pdpxc-8.0"), rules{Anchor: re(`^percona-haproxy$`)}),
			debSrc(perconaRepos("", "pdpxc-97-lts", "pdpxc-84-lts", "pdpxc-8.0"), rules{Anchor: re(`^percona-haproxy$`)}),
		},
	},
	{
		Keyword: "percona-search-mongodb", Display: "Percona Search for MongoDB", Series: seriesN(2),
		Sources: []source{
			rpmSrc(perconaRepos("", "ps4m"), rules{Anchor: re(`^percona-search-mongodb$`)}),
			debSrc(perconaRepos("", "ps4m"), rules{Anchor: re(`^percona-search-mongodb$`)}),
		},
	},
	{
		Keyword: "sysbench", Display: "Sysbench", Series: seriesN(1),
		Sources: []source{
			rpmSrc(perconaRepos("", "sysbench"), rules{Anchor: re(`^sysbench$`)}),
			debSrc(perconaRepos("", "sysbench"), rules{Anchor: re(`^sysbench$`)}),
		},
	},
}

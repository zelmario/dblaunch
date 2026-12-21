package main

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"sync"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// perconaIndex is the top-level listing of repo.percona.com. Percona adds
// one repository per new series (psmdb-90, ppg-20, ps-10x-innovation).
// Reading the listing finds them, so a new series reaches the catalogue
// the night it is published, without a code change.
const perconaIndex = "https://repo.percona.com/"

var (
	perconaNamesOnce sync.Once
	perconaNames     []string
	perconaNamesErr  error
	hrefDir          = regexp.MustCompile(`href="([a-z0-9][a-z0-9.-]*)/"`)
)

func (g *generator) perconaRepoNames() ([]string, error) {
	perconaNamesOnce.Do(func() {
		b, err := g.f.get(perconaIndex)
		if err != nil {
			perconaNamesErr = err
			return
		}
		perconaNames = parseIndex(string(b))
	})
	return perconaNames, perconaNamesErr
}

func parseIndex(html string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range hrefDir.FindAllStringSubmatch(html, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// newRepos returns the names that match rx and are not known, newest
// series first (by the first number in the name: psmdb-90 before psmdb-83).
func newRepos(names []string, rx *regexp.Regexp, known []string) []string {
	k := map[string]bool{}
	for _, n := range known {
		k[n] = true
	}
	var out []string
	for _, n := range names {
		if rx.MatchString(n) && !k[n] {
			out = append(out, n)
		}
	}
	num := regexp.MustCompile(`\d+`)
	sort.SliceStable(out, func(i, j int) bool {
		a, _ := strconv.Atoi(num.FindString(out[i]))
		b, _ := strconv.Atoi(num.FindString(out[j]))
		return a > b
	})
	return out
}

var reported sync.Map

// perconaSeriesRepos is perconaRepos for a product with one repository
// per series: the known repositories plus any new one whose name matches
// pattern, ahead of them. Without the listing, the known ones are used.
func perconaSeriesRepos(module, pattern string, known ...string) func(*generator, target) ([]catalog.Repo, error) {
	rx := regexp.MustCompile(pattern)
	return func(g *generator, t target) ([]catalog.Repo, error) {
		names := known
		if all, err := g.perconaRepoNames(); err != nil {
			if _, dup := reported.LoadOrStore("listing", true); !dup {
				fmt.Fprintf(os.Stderr, "dblaunch-catalog: %s: %v; using the known Percona repositories only\n", perconaIndex, err)
			}
		} else if extra := newRepos(all, rx, known); len(extra) > 0 {
			for _, n := range extra {
				if _, dup := reported.LoadOrStore(n, true); !dup {
					fmt.Fprintf(os.Stderr, "dblaunch-catalog: new Percona repository %s, reading it too\n", n)
				}
			}
			names = append(append([]string(nil), extra...), known...)
		}
		return perconaRepos(module, names...)(g, t)
	}
}

// Series lists of other vendors. Each is read once per run; a series newer
// than the newest known one is added, so an old series the vendor still
// lists (MongoDB 4.2) is not picked up by accident.
const (
	pgdgIndex  = "https://download.postgresql.org/pub/repos/yum/"
	mongoIndex = "https://s3.amazonaws.com/repo.mongodb.org?prefix=yum/redhat/9/mongodb-org/&delimiter=/"
	mysqlIndex = "https://repo.mysql.com/yum/"
)

var (
	listings   sync.Map // url -> *listingOnce
	s3Prefix   = regexp.MustCompile(`<Prefix>[^<]*/([^/<]+)/</Prefix>`)
	hrefAnyDir = regexp.MustCompile(`(?i)href="([^"/?]+)/"`)
)

type listingOnce struct {
	once  sync.Once
	names []string
	err   error
}

func (g *generator) listing(url string, rx *regexp.Regexp) ([]string, error) {
	v, _ := listings.LoadOrStore(url, &listingOnce{})
	l := v.(*listingOnce)
	l.once.Do(func() {
		b, err := g.f.get(url)
		if err != nil {
			l.err = err
			return
		}
		for _, m := range rx.FindAllStringSubmatch(string(b), -1) {
			l.names = append(l.names, m[1])
		}
	})
	return l.names, l.err
}

// compareVersions compares dotted numeric versions: 19 > 9.6, 9.0 > 8.3.
func compareVersions(a, b string) int {
	pa, pb := regexp.MustCompile(`\.`).Split(a, -1), regexp.MustCompile(`\.`).Split(b, -1)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

// newerSeries returns the versions in names (after match extracts them)
// newer than every known one, newest first.
func newerSeries(names []string, match *regexp.Regexp, known []string) []string {
	top := ""
	for _, k := range known {
		if top == "" || compareVersions(k, top) > 0 {
			top = k
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		m := match.FindStringSubmatch(n)
		if m == nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		if compareVersions(m[1], top) > 0 {
			out = append(out, m[1])
		}
	}
	sort.Slice(out, func(i, j int) bool { return compareVersions(out[i], out[j]) > 0 })
	return out
}

// discoverSeries returns known plus the newer series a vendor index lists.
// Without a generator (tests) or the index, it returns known.
func (g *generator) discoverSeries(index string, list, match *regexp.Regexp, vendor string, known []string) []string {
	if g == nil {
		return known
	}
	names, err := g.listing(index, list)
	if err != nil {
		if _, dup := reported.LoadOrStore(index, true); !dup {
			fmt.Fprintf(os.Stderr, "dblaunch-catalog: %s: %v; using the known %s series only\n", index, err, vendor)
		}
		return known
	}
	extra := newerSeries(names, match, known)
	for _, s := range extra {
		if _, dup := reported.LoadOrStore(vendor+s, true); !dup {
			fmt.Fprintf(os.Stderr, "dblaunch-catalog: new %s series %s, reading it too\n", vendor, s)
		}
	}
	return append(extra, known...)
}

func (g *generator) pgMajors() []string {
	return g.discoverSeries(pgdgIndex, hrefAnyDir, regexp.MustCompile(`^(\d+)$`), "PostgreSQL", pgMajors)
}

func (g *generator) mongoSeries() []string {
	return g.discoverSeries(mongoIndex, s3Prefix, regexp.MustCompile(`^(\d+\.\d+)$`), "MongoDB", mongoSeries)
}

type mysqlStream struct{ path, id, comp string }

// mysqlStreams adds the LTS streams repo.mysql.com gained since this list
// was written, named as Oracle names 8.4 and 9.7.
func (g *generator) mysqlStreams() []mysqlStream {
	var known []string
	rx := regexp.MustCompile(`^mysql-(\d+\.\d+)-community$`)
	for _, s := range mysqlStreams {
		if m := rx.FindStringSubmatch(s.path); m != nil {
			known = append(known, m[1])
		}
	}
	all := g.discoverSeries(mysqlIndex, hrefAnyDir, rx, "MySQL", known)
	var out []mysqlStream
	for _, v := range all[:len(all)-len(known)] {
		out = append(out, mysqlStream{"mysql-" + v + "-community", "mysql-" + v + "-lts-community", "mysql-" + v + "-lts"})
	}
	return append(out, mysqlStreams...)
}

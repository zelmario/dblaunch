package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/zelmario/dblaunch/internal/catalog"
)

type generator struct {
	f       *fetcher
	curated map[string]map[string]string
	verbose bool

	mu       sync.Mutex
	indexes  map[string]*indexCall
	listings map[string]*listingCall

	mariadbOnce sync.Once
	mariadbVers []string
	mariadbErr  error
}

type listingCall struct {
	done chan struct{}
	dirs map[string]bool
	err  error
}

type indexCall struct {
	done chan struct{}
	ix   index
	err  error
}

func newGenerator(f *fetcher, curated map[string]map[string]string, verbose bool) *generator {
	return &generator{f: f, curated: curated, verbose: verbose, indexes: map[string]*indexCall{}, listings: map[string]*listingCall{}}
}

func (g *generator) logf(format string, args ...any) {
	if g.verbose {
		log.Printf(format, args...)
	}
}

// indexFor returns the parsed package index of repo for arch. Each index
// URL is downloaded and parsed once per run, however many products, OSes
// or arches read it.
func (g *generator) indexFor(r catalog.Repo, arch string) (index, error) {
	var urls []string
	if r.Kind == "rpm" {
		urls = []string{r.BaseURL + "repodata/repomd.xml"}
	} else {
		p := fmt.Sprintf("%s/dists/%s/%s/binary-%s/Packages", r.BaseURL, r.Suite, r.Comps, debArch(arch))
		urls = []string{p + ".gz", p + ".bz2", p}
	}
	key := urls[0]
	g.mu.Lock()
	if c, ok := g.indexes[key]; ok {
		g.mu.Unlock()
		<-c.done
		return c.ix, c.err
	}
	c := &indexCall{done: make(chan struct{})}
	g.indexes[key] = c
	g.mu.Unlock()

	if r.Kind == "rpm" {
		c.ix, c.err = g.rpmIndex(urls[0], r.BaseURL)
	} else {
		c.ix, c.err = g.debIndex(urls)
	}
	close(c.done)
	return c.ix, c.err
}

func (g *generator) rpmIndex(repomdURL, base string) (index, error) {
	b, err := g.f.get(repomdURL)
	if err != nil {
		return nil, err
	}
	href, err := primaryHref(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", repomdURL, err)
	}
	if strings.HasSuffix(href, ".zst") || strings.HasSuffix(href, ".xz") {
		// No zstd or xz in the standard library: read the file names
		// from the directory listing instead.
		b, err := g.f.get(base)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", base, err)
		}
		ix := parseRPMListing(b)
		if len(ix) == 0 {
			return nil, fmt.Errorf("%s: %s is %w and the directory listing has no packages", base, href, errUnsupported)
		}
		return ix, nil
	}
	u := base + href
	b, err = g.f.get(u)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return nil, fmt.Errorf("%s: listed in repomd.xml but missing", u)
		}
		return nil, err
	}
	rd, err := decompress(u, b)
	if err != nil {
		return nil, err
	}
	ix, err := parsePrimary(rd)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	return ix, nil
}

func (g *generator) debIndex(urls []string) (index, error) {
	for _, u := range urls {
		b, err := g.f.get(u)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var rd io.Reader
		if rd, err = decompress(u, b); err != nil {
			return nil, err
		}
		ix, err := parsePackages(rd)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u, err)
		}
		return ix, nil
	}
	return nil, errNotFound
}

var mariadbDirRe = regexp.MustCompile(`href="mariadb-(\d+\.\d+\.\d+)/"`)

// mariadbMinSeries is the oldest MariaDB series scanned: the oldest one
// anydbver offers (10.1 on el7).
const mariadbMinSeries = "10.1"

// mariadbVersions lists the MariaDB versions in archive.mariadb.org from
// mariadbMinSeries on, whatever their support status.
func (g *generator) mariadbVersions() ([]string, error) {
	g.mariadbOnce.Do(func() {
		b, err := g.f.get("https://archive.mariadb.org/")
		if err != nil {
			g.mariadbErr = fmt.Errorf("archive.mariadb.org index: %w", err)
			return
		}
		seen := map[string]bool{}
		for _, m := range mariadbDirRe.FindAllStringSubmatch(string(b), -1) {
			v := m[1]
			if catalog.CompareVersions(seriesN(2)(v), mariadbMinSeries) >= 0 && !seen[v] {
				seen[v] = true
				g.mariadbVers = append(g.mariadbVers, v)
			}
		}
		sort.Slice(g.mariadbVers, func(i, j int) bool {
			return catalog.CompareVersions(g.mariadbVers[i], g.mariadbVers[j]) > 0
		})
	})
	return g.mariadbVers, g.mariadbErr
}

var dirRe = regexp.MustCompile(`href="([^"/?#]+)/"`)

// parseDirListing returns the subdirectory names of an HTML directory
// listing.
func parseDirListing(b []byte) map[string]bool {
	out := map[string]bool{}
	for _, m := range dirRe.FindAllSubmatch(b, -1) {
		if n := string(m[1]); n != ".." && n != "." {
			out[n] = true
		}
	}
	return out
}

// listed reports whether the directory listing at dirURL has the
// subdirectory name. A missing listing means no; a listing that cannot be
// read for another reason means yes, so the repository is still tried.
func (g *generator) listed(dirURL, name string) bool {
	g.mu.Lock()
	c, ok := g.listings[dirURL]
	if !ok {
		c = &listingCall{done: make(chan struct{})}
		g.listings[dirURL] = c
	}
	g.mu.Unlock()
	if ok {
		<-c.done
	} else {
		b, err := g.f.get(dirURL)
		c.err = err
		if err == nil {
			c.dirs = parseDirListing(b)
		}
		close(c.done)
	}
	if errors.Is(c.err, errNotFound) {
		return false
	}
	if c.err != nil || len(c.dirs) == 0 {
		return true
	}
	return c.dirs[name]
}

// upstreamVersion is the package version without packaging suffixes.
func upstreamVersion(p pkg) string {
	if i := strings.IndexAny(p.Ver, "+~"); i > 0 {
		return p.Ver[:i]
	}
	return p.Ver
}

var preRelease = regexp.MustCompile(`~(alpha|beta|rc|pre|dev)`)

// vendorVersion turns a package version into the version users type:
// upstream version plus the leading number of the release ("8.4.3" and
// "3.1.el9" give "8.4.3-3"). An upstream version that already carries a
// build ("8.4.3-3" in Percona's deb packages) is used as it is. Packaging
// suffixes after "+" or "~" ("11.4.4+maria~ubu2204") are dropped.
func vendorVersion(p pkg) string {
	ver := upstreamVersion(p)
	if strings.Contains(ver, "-") {
		return ver
	}
	p.Ver = ver
	n := 0
	for n < len(p.Rel) && p.Rel[n] >= '0' && p.Rel[n] <= '9' {
		n++
	}
	if n == 0 {
		return p.Ver
	}
	return p.Ver + "-" + p.Rel[:n]
}

func archOK(kind, want, have string) bool {
	if kind == "deb" {
		return have == debArch(want) || have == "all"
	}
	return have == want || have == "noarch"
}

func spec(kind string, p pkg) string {
	if kind == "deb" {
		return p.Name + "=" + p.evr()
	}
	s := p.Ver + "-" + p.Rel
	if p.Epoch != "" && p.Epoch != "0" {
		s = p.Epoch + ":" + s
	}
	return p.Name + "-" + s + "." + p.Arch
}

// buildReleases makes the releases one repository holds for one target.
func buildReleases(pr *product, src source, repo catalog.Repo, ix index, t target) []catalog.Release {
	kind := src.Kind
	pick := func(name string) []pkg {
		var out []pkg
		for _, p := range ix[name] {
			if archOK(kind, t.Arch, p.Arch) {
				out = append(out, p)
			}
		}
		return out
	}
	exact := func(name string, a pkg) (pkg, bool) {
		for _, p := range pick(name) {
			if p.evr() == a.evr() {
				return p, true
			}
		}
		return pkg{}, false
	}
	newest := func(cands []pkg) (pkg, bool) {
		var best pkg
		ok := false
		for _, p := range cands {
			if !ok || compareEVR(p, best) > 0 {
				best, ok = p, true
			}
		}
		return best, ok
	}
	nearest := func(name string, a pkg) (pkg, bool) {
		if p, ok := exact(name, a); ok {
			return p, true
		}
		var older []pkg
		for _, p := range pick(name) {
			if compareEVR(p, a) <= 0 {
				older = append(older, p)
			}
		}
		return newest(older)
	}

	// One anchor per vendor version: the highest build wins.
	type anchor struct {
		p   pkg
		sub []string
	}
	anchors := map[string]anchor{}
	var names []string
	for name := range ix {
		if src.Rules.Anchor.MatchString(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		sub := src.Rules.Anchor.FindStringSubmatch(name)
		for _, p := range pick(name) {
			if preRelease.MatchString(p.Ver) {
				continue // Debian pre-release such as 19~beta1
			}
			v := vendorVersion(p)
			if pr.PlainVersion {
				v = upstreamVersion(p)
			}
			if cur, ok := anchors[v]; !ok || compareEVR(p, cur.p) > 0 {
				anchors[v] = anchor{p, sub}
			}
		}
	}

	var out []catalog.Release
	for v, a := range anchors {
		expand := func(s string) string {
			for i := 1; i < len(a.sub); i++ {
				s = strings.ReplaceAll(s, fmt.Sprintf("{%d}", i), a.sub[i])
			}
			return s
		}
		set := []pkg{a.p}
		complete := true
		for _, n := range src.Rules.With {
			p, ok := exact(expand(n), a.p)
			if !ok {
				complete = false
				break
			}
			set = append(set, p)
		}
		if !complete {
			continue
		}
		for _, n := range src.Rules.Optional {
			// Percona's aarch64 shared-compat RPMs require x86_64 glibc
			// symbols (GLIBC_2.2.5) and cannot be installed: PXC 8.0 on
			// el8/aarch64 failed with "nothing provides libc.so.6(GLIBC_2.4)".
			// They only carry old client libraries, so leave them out there.
			if t.Arch == "aarch64" && strings.Contains(strings.ToLower(n), "shared-compat") {
				continue
			}
			if p, ok := exact(expand(n), a.p); ok {
				set = append(set, p)
			}
		}
		for _, n := range src.Rules.Nearest {
			if p, ok := nearest(expand(n), a.p); ok {
				set = append(set, p)
			}
		}
		for _, n := range src.Rules.Latest {
			if p, ok := newest(pick(expand(n))); ok {
				set = append(set, p)
			}
		}
		for _, n := range src.Rules.LatestOneOf {
			if p, ok := newest(pick(expand(n))); ok {
				set = append(set, p)
				break
			}
		}
		if kind == "deb" {
			set = debClosure(set, pick, nil)
		}
		inSet := map[string]bool{}
		for _, p := range set {
			inSet[p.Name] = true
		}
		rel := catalog.Release{
			Version:        v,
			Series:         pr.Series(v),
			OS:             t.OS,
			Arch:           t.Arch,
			Repo:           repo,
			PackageVersion: a.p.evr(),
		}
		for _, p := range set {
			rel.Packages = append(rel.Packages, spec(kind, p))
		}
		for feature, list := range src.Rules.Extras {
			var extra []pkg
			for _, n := range list {
				p, ok := nearest(expand(n), a.p)
				if !ok {
					extra = nil
					break
				}
				extra = append(extra, p)
			}
			if len(extra) == 0 {
				continue
			}
			if kind == "deb" {
				extra = debClosure(extra, pick, inSet)
			}
			if rel.Extras == nil {
				rel.Extras = map[string][]string{}
			}
			for _, p := range extra {
				rel.Extras[feature] = append(rel.Extras[feature], spec(kind, p))
			}
		}
		out = append(out, rel)
	}
	return out
}

// debClosure adds the packages that set depends on at an exact version
// ("pkg (= 8.4.3-3-1.bookworm)") and that the same index holds. apt does
// not backtrack, so every such dependency must be pinned too. Names in
// skip are already pinned elsewhere and are not added.
func debClosure(set []pkg, pick func(string) []pkg, skip map[string]bool) []pkg {
	have := map[string]bool{}
	for n := range skip {
		have[n] = true
	}
	for _, p := range set {
		have[p.Name] = true
	}
	for i := 0; i < len(set); i++ {
		for _, d := range set[i].Deps {
			if have[d.Name] {
				continue
			}
			for _, p := range pick(d.Name) {
				if p.evr() == d.Version {
					set = append(set, p)
					have[d.Name] = true
					break
				}
			}
		}
	}
	return set
}

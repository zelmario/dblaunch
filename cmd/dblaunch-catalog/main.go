// Command dblaunch-catalog builds dblaunch's version catalogue from vendor
// repository metadata: dnf repodata (repomd.xml, primary.xml) and apt
// Packages indexes.
//
//	go run ./cmd/dblaunch-catalog -o catalog.json.gz [-products a,b] [-os el9,...] [-arch x86_64]
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/catalog"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("dblaunch-catalog: ")
	var (
		out      = flag.String("o", "", "output file (required); a .gz suffix compresses it")
		prodList = flag.String("products", "", "comma-separated product keywords (default: all)")
		osList   = flag.String("os", strings.Join(osOrder, ","), "comma-separated OS list")
		archList = flag.String("arch", strings.Join(archOrder, ","), "comma-separated architectures")
		cacheDir = flag.String("cache", defaultCacheDir(), "HTTP cache directory, shared by every run (empty disables it; $DBLAUNCH_CATALOG_CACHE sets the default)")
		maxAge   = flag.Duration("max-age", 6*time.Hour, "reuse cached metadata younger than this without a request")
		perHost  = flag.Int("per-host", 4, "concurrent requests per host")
		minMajor = flag.String("min-series", "", "drop releases of older series, per product: percona-server=8.0,postgresql=15")
		verbose  = flag.Bool("v", false, "log every repository")
		base     = flag.String("base", "", "keep the products of this catalogue file that -products does not select")
	)
	flag.Parse()
	if *out == "" {
		flag.Usage()
		os.Exit(2)
	}

	selected, err := selectProducts(*prodList)
	if err != nil {
		log.Fatal(err)
	}
	targets, err := selectTargets(*osList, *archList)
	if err != nil {
		log.Fatal(err)
	}
	minSeries, err := parseMinSeries(*minMajor)
	if err != nil {
		log.Fatal(err)
	}
	curated, err := catalog.CuratedSeries()
	if err != nil {
		log.Fatal(err)
	}

	start := time.Now()
	f := newFetcher(*cacheDir, *maxAge, *perHost)
	g := newGenerator(f, curated, *verbose)
	cat, warnings := g.run(selected, targets, minSeries)
	if *base != "" {
		old, err := catalog.Load(*base)
		if err != nil {
			log.Fatal(err)
		}
		chosen := map[string]bool{}
		for _, p := range selected {
			chosen[p.Keyword] = true
		}
		for k, p := range old.Products {
			if !chosen[k] {
				cat.Products[k] = p
			}
		}
		cat.Sort()
	}
	cat.Generated = time.Now().UTC().Truncate(time.Second)
	if err := cat.Save(*out); err != nil {
		log.Fatal(err)
	}
	for _, w := range warnings {
		log.Print("warning: ", w)
	}

	total := 0
	for _, p := range selected {
		cp := cat.Products[p.Keyword]
		if cp == nil {
			log.Printf("%-24s no releases", p.Keyword)
			continue
		}
		total += len(cp.Releases)
		log.Printf("%-24s %5d releases  %s", p.Keyword, len(cp.Releases), platformSummary(cp))
	}
	st, _ := os.Stat(*out)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	cacheNote := "cache disabled"
	if *cacheDir != "" {
		cacheNote = "cache " + *cacheDir
	}
	log.Printf("%d releases, %s, %.2f MB; %d requests (%d not modified), %d served from cache, %.1f MB downloaded, %s; %s",
		total, *out, float64(size)/1e6, f.requests.Load(), f.notModified.Load(), f.cached.Load(),
		float64(f.bytes.Load())/1e6, time.Since(start).Round(100*time.Millisecond), cacheNote)
}

// defaultCacheDir is $DBLAUNCH_CATALOG_CACHE when set, else
// dblaunch/catalog-http under the user cache directory
// ($XDG_CACHE_HOME or ~/.cache on Linux, ~/Library/Caches on macOS), else
// under the system temporary directory. Every run without -cache shares
// it, so a second run reuses the first one's downloads.
func defaultCacheDir() string {
	if d := os.Getenv("DBLAUNCH_CATALOG_CACHE"); d != "" {
		return d
	}
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "dblaunch", "catalog-http")
}

func selectProducts(list string) ([]*product, error) {
	if list == "" {
		out := make([]*product, len(products))
		for i := range products {
			out[i] = &products[i]
		}
		return out, nil
	}
	var out []*product
	for _, k := range strings.Split(list, ",") {
		k = strings.TrimSpace(k)
		found := false
		for i := range products {
			if products[i].Keyword == k {
				out = append(out, &products[i])
				found = true
			}
		}
		if !found {
			var known []string
			for _, p := range products {
				known = append(known, p.Keyword)
			}
			return nil, fmt.Errorf("unknown product %q (known: %s)", k, strings.Join(known, ", "))
		}
	}
	return out, nil
}

func selectTargets(osList, archList string) ([]target, error) {
	var out []target
	for _, o := range strings.Split(osList, ",") {
		o = strings.TrimSpace(o)
		if _, ok := osDefs[o]; !ok {
			return nil, fmt.Errorf("unknown OS %q (known: %s)", o, strings.Join(osOrder, ", "))
		}
		for _, a := range strings.Split(archList, ",") {
			a = strings.TrimSpace(a)
			if a != "x86_64" && a != "aarch64" {
				return nil, fmt.Errorf("unknown arch %q (known: x86_64, aarch64)", a)
			}
			out = append(out, target{o, a})
		}
	}
	return out, nil
}

func parseMinSeries(s string) (map[string]string, error) {
	out := map[string]string{}
	if s == "" {
		return out, nil
	}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("-min-series: want product=series, got %q", kv)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

func platformSummary(p *catalog.Product) string {
	n := map[string]int{}
	for _, r := range p.Releases {
		n[r.OS+"/"+r.Arch]++
	}
	var keys []string
	for k := range n {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, n[k]))
	}
	return strings.Join(parts, " ")
}

// job is one product source on one target; its repos are read in order.
type job struct {
	prod, src int
	t         target
	rels      [][]catalog.Release // per repo, in repo order
	err       error
}

func (g *generator) run(selected []*product, targets []target, minSeries map[string]string) (*catalog.Catalog, []string) {
	var jobs []*job
	for pi, p := range selected {
		for si, s := range p.Sources {
			for _, t := range targets {
				if s.appliesTo(t) {
					jobs = append(jobs, &job{prod: pi, src: si, t: t})
				}
			}
		}
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			p := selected[j.prod]
			s := p.Sources[j.src]
			if s.Releases != nil {
				rels, err := s.Releases(g, j.t)
				j.rels, j.err = [][]catalog.Release{rels}, err
				g.logf("%s %s/%s: %d releases", p.Keyword, j.t.OS, j.t.Arch, len(rels))
				return
			}
			repos, err := s.Repos(g, j.t)
			if err != nil {
				j.err = err
				return
			}
			j.rels = make([][]catalog.Release, len(repos))
			var rwg sync.WaitGroup
			var mu sync.Mutex
			for ri, r := range repos {
				rwg.Add(1)
				go func(ri int, r catalog.Repo) {
					defer rwg.Done()
					ix, err := g.indexFor(r, j.t.Arch)
					if errors.Is(err, errNotFound) {
						g.logf("%s %s/%s %s: not published", p.Keyword, j.t.OS, j.t.Arch, r.BaseURL)
						return
					}
					if err != nil {
						mu.Lock()
						if j.err == nil {
							j.err = err
						}
						mu.Unlock()
						return
					}
					rels := buildReleases(p, s, r, ix, j.t)
					g.logf("%s %s/%s %s %s: %d releases", p.Keyword, j.t.OS, j.t.Arch, r.BaseURL, r.Suite, len(rels))
					j.rels[ri] = rels
				}(ri, r)
			}
			rwg.Wait()
		}(j)
	}
	wg.Wait()

	cat := &catalog.Catalog{SchemaVersion: catalog.SchemaVersion, Products: map[string]*catalog.Product{}}
	var warnings []string
	for pi, p := range selected {
		cp := &catalog.Product{Keyword: p.Keyword, Display: p.Display}
		seen := map[string]bool{}
		for _, j := range jobs {
			if j.prod != pi {
				continue
			}
			if j.err != nil {
				warnings = append(warnings, fmt.Sprintf("%s %s/%s: %v", p.Keyword, j.t.OS, j.t.Arch, j.err))
			}
			for _, rels := range j.rels {
				for _, r := range rels {
					if min := minSeries[p.Keyword]; min != "" && catalog.CompareVersions(r.Series, min) < 0 {
						continue
					}
					key := r.Version + "|" + r.OS + "|" + r.Arch
					if seen[key] {
						continue // an earlier repository already has it
					}
					seen[key] = true
					cp.Releases = append(cp.Releases, r)
				}
			}
		}
		if len(cp.Releases) == 0 {
			continue
		}
		series := map[string]bool{}
		for _, r := range cp.Releases {
			series[r.Series] = true
		}
		for s := range series {
			st, listed := catalog.SeriesStatusFor(g.curated[p.Keyword], s)
			if !listed && g.curated[p.Keyword] != nil && st != catalog.StatusEOL {
				warnings = append(warnings, fmt.Sprintf("%s series %s is not in series.json; marked %s", p.Keyword, s, st))
			}
			cp.Series = append(cp.Series, catalog.Series{Name: s, Status: st})
		}
		cat.Products[p.Keyword] = cp
	}
	cat.Sort()
	sort.Strings(warnings)
	return cat, warnings
}

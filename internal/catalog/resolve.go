package catalog

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Series status values.
const (
	StatusLTS     = "lts"
	StatusGA      = "ga"
	StatusPreview = "preview"
	StatusEOL     = "eol"
)

// Sentinel errors, matched with errors.Is against the typed errors below.
var (
	ErrUnknownProduct = errors.New("unknown product")
	ErrNoPlatform     = errors.New("no release for this OS and architecture")
	ErrNoVersion      = errors.New("no matching version")
)

// UnknownProductError is returned when the keyword is not in the catalogue.
type UnknownProductError struct {
	Keyword string
	Known   []string // every product keyword in the catalogue, sorted
}

func (e *UnknownProductError) Error() string {
	return fmt.Sprintf("unknown product %q", e.Keyword)
}

func (e *UnknownProductError) Is(target error) bool { return target == ErrUnknownProduct }

// NoPlatformError is returned when the product has no release at all for
// the requested OS and architecture.
type NoPlatformError struct {
	Keyword   string
	OS, Arch  string
	Available []string // "os/arch" pairs that have releases, sorted
}

func (e *NoPlatformError) Error() string {
	msg := fmt.Sprintf("%s has no release for %s/%s", e.Keyword, e.OS, e.Arch)
	if len(e.Available) > 0 {
		msg += " (available on " + strings.Join(e.Available, ", ") + ")"
	}
	return msg
}

func (e *NoPlatformError) Is(target error) bool { return target == ErrNoPlatform }

// NoVersionError is returned when the product exists on the platform but no
// release matches the requested version.
type NoVersionError struct {
	Keyword  string
	Spec     string
	OS, Arch string
	// Nearest is the release on this platform closest to Spec, if any.
	Nearest string
	// Elsewhere lists the "os/arch" pairs where Spec does match.
	Elsewhere []string
}

func (e *NoVersionError) Error() string {
	spec := e.Spec
	if spec == "" {
		spec = "latest"
	}
	msg := fmt.Sprintf("%s has no version %s for %s/%s", e.Keyword, spec, e.OS, e.Arch)
	var hints []string
	if e.Nearest != "" {
		hints = append(hints, "nearest: "+e.Nearest)
	}
	if len(e.Elsewhere) > 0 {
		hints = append(hints, "available on "+strings.Join(e.Elsewhere, ", "))
	}
	if len(hints) > 0 {
		msg += " (" + strings.Join(hints, "; ") + ")"
	}
	return msg
}

func (e *NoVersionError) Is(target error) bool { return target == ErrNoVersion }

// Product returns the product for keyword or an *UnknownProductError.
func (c *Catalog) Product(keyword string) (*Product, error) {
	if p, ok := c.Products[keyword]; ok && p != nil {
		return p, nil
	}
	known := make([]string, 0, len(c.Products))
	for k := range c.Products {
		known = append(known, k)
	}
	sort.Strings(known)
	return nil, &UnknownProductError{Keyword: keyword, Known: known}
}

// SeriesStatus returns the status of a series, or "" when the product does
// not list it.
func (p *Product) SeriesStatus(name string) string {
	for _, s := range p.Series {
		if s.Name == name {
			return s.Status
		}
	}
	return ""
}

// Versions lists the releases of keyword for os and arch, newest first.
// An empty os or arch matches any value, which lists every platform.
func (c *Catalog) Versions(keyword, os, arch string) ([]Release, error) {
	p, err := c.Product(keyword)
	if err != nil {
		return nil, err
	}
	out := p.releasesFor(os, arch)
	if len(out) == 0 && (os != "" || arch != "") {
		return nil, &NoPlatformError{Keyword: keyword, OS: os, Arch: arch, Available: p.platforms()}
	}
	return out, nil
}

// Resolve picks the release of keyword that a version spec means on os and
// arch.
//
//   - "" or "latest": the newest release of the newest lts series that has a
//     release for os and arch; when no lts series has one, the newest ga
//     series. preview and eol series are never picked.
//   - anything else: the release whose version equals spec; otherwise the
//     newest release whose version starts with spec+"." or spec+"-", so
//     "8.4" matches "8.4.3-3" and "8.4.1" never matches "8.4.13".
func (c *Catalog) Resolve(keyword, spec, os, arch string) (*Release, error) {
	p, err := c.Product(keyword)
	if err != nil {
		return nil, err
	}
	rels := p.releasesFor(os, arch)
	if len(rels) == 0 {
		return nil, &NoPlatformError{Keyword: keyword, OS: os, Arch: arch, Available: p.platforms()}
	}
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "latest" {
		if r := p.latest(rels); r != nil {
			return r, nil
		}
		return nil, &NoVersionError{Keyword: keyword, Spec: spec, OS: os, Arch: arch, Nearest: rels[0].Version}
	}
	if r := matchSpec(rels, spec); r != nil {
		return r, nil
	}
	e := &NoVersionError{Keyword: keyword, Spec: spec, OS: os, Arch: arch, Nearest: nearest(rels, spec)}
	seen := map[string]bool{}
	for i := range p.Releases {
		r := &p.Releases[i]
		pf := r.OS + "/" + r.Arch
		if !seen[pf] && matchSpec([]Release{*r}, spec) != nil {
			seen[pf] = true
			e.Elsewhere = append(e.Elsewhere, pf)
		}
	}
	sort.Strings(e.Elsewhere)
	return nil, e
}

// releasesFor returns copies of the releases for os and arch, newest first.
func (p *Product) releasesFor(os, arch string) []Release {
	var out []Release
	for _, r := range p.Releases {
		if (os == "" || r.OS == os) && (arch == "" || r.Arch == arch) {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return CompareVersions(out[i].Version, out[j].Version) > 0
	})
	return out
}

func (p *Product) platforms() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range p.Releases {
		pf := r.OS + "/" + r.Arch
		if !seen[pf] {
			seen[pf] = true
			out = append(out, pf)
		}
	}
	sort.Strings(out)
	return out
}

// latest implements the "" and "latest" spec. rels is sorted newest first.
func (p *Product) latest(rels []Release) *Release {
	for _, status := range []string{StatusLTS, StatusGA} {
		var best *Release
		for i := range rels {
			r := &rels[i]
			if p.SeriesStatus(r.Series) != status {
				continue
			}
			if best == nil || CompareVersions(r.Series, best.Series) > 0 {
				best = r // first hit per series is its newest release
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// matchSpec returns the release spec names in rels (sorted newest first).
func matchSpec(rels []Release, spec string) *Release {
	for i := range rels {
		if rels[i].Version == spec {
			return &rels[i]
		}
	}
	for i := range rels {
		v := rels[i].Version
		if strings.HasPrefix(v, spec+".") || strings.HasPrefix(v, spec+"-") {
			return &rels[i]
		}
	}
	return nil
}

// nearest suggests the release closest to spec: the one sharing the
// longest run of leading version tokens; on a tie, the one whose next
// number is closest to the spec's ("8.0.35" suggests "8.0.36-28" before
// "8.0.46-37"); then the newer one.
func nearest(rels []Release, spec string) string {
	st := versionTokens(spec)
	best, bestLen, bestDist := "", -1, -1
	for _, r := range rels {
		rt := versionTokens(r.Version)
		n := 0
		for n < len(rt) && n < len(st) && rt[n] == st[n] {
			n++
		}
		dist := -1
		if n < len(rt) && n < len(st) {
			dist = numDistance(rt[n], st[n])
		}
		better := n > bestLen ||
			(n == bestLen && dist >= 0 && (bestDist < 0 || dist < bestDist))
		if better {
			best, bestLen, bestDist = r.Version, n, dist
		}
	}
	return best
}

// numDistance is |a-b| for two short digit tokens, or -1.
func numDistance(a, b string) int {
	if len(a) > 9 || len(b) > 9 || !isDigit(a[0]) || !isDigit(b[0]) {
		return -1
	}
	x, y := atoi(a), atoi(b)
	if x > y {
		return x - y
	}
	return y - x
}

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

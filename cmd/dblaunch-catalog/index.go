package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// pkg is one binary package from a repository index.
type pkg struct {
	Name  string
	Arch  string // rpm arch or deb Architecture
	Epoch string // "" or "0" when none
	Ver   string // rpm version, deb upstream version
	Rel   string // rpm release, deb revision
	Deps  []dep  // deb Depends and Pre-Depends, "=" constraints only
}

// dep is an exact-version dependency, "name (= version)".
type dep struct{ Name, Version string }

// index is a parsed repository index: packages by name.
type index map[string][]pkg

func (ix index) add(p pkg) { ix[p.Name] = append(ix[p.Name], p) }

// evr is the full version string as the package manager shows it.
func (p pkg) evr() string {
	s := p.Ver
	if p.Rel != "" {
		s += "-" + p.Rel
	}
	if p.Epoch != "" && p.Epoch != "0" {
		s = p.Epoch + ":" + s
	}
	return s
}

// compareEVR orders two packages of the same name.
func compareEVR(a, b pkg) int {
	ea, eb := a.Epoch, b.Epoch
	if ea == "" {
		ea = "0"
	}
	if eb == "" {
		eb = "0"
	}
	if d := catalog.CompareVersions(ea, eb); d != 0 {
		return d
	}
	if d := catalog.CompareVersions(a.Ver, b.Ver); d != 0 {
		return d
	}
	return catalog.CompareVersions(a.Rel, b.Rel)
}

// errUnsupported marks metadata compressed with a format the Go standard
// library cannot read (xz, zstd).
var errUnsupported = errors.New("compression not supported by the Go standard library")

// decompress picks the decoder from the content: gzip and bzip2 by their
// magic bytes, xz and zstd by the URL suffix, anything else as plain text.
func decompress(u string, b []byte) (io.Reader, error) {
	switch {
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		return newGzipMembers(bytes.NewReader(b))
	case bytes.HasPrefix(b, []byte("BZh")):
		return bzip2.NewReader(bytes.NewReader(b)), nil
	case strings.HasSuffix(u, ".xz"), strings.HasSuffix(u, ".zst"):
		return nil, fmt.Errorf("%s: %w", u, errUnsupported)
	}
	return bytes.NewReader(b), nil
}

// gzipMembers reads every gzip member of a stream and ignores trailing
// bytes that are not a gzip header (some vendors pad their Packages.gz).
type gzipMembers struct {
	src *bytes.Reader
	zr  *gzip.Reader
}

func newGzipMembers(src *bytes.Reader) (*gzipMembers, error) {
	zr, err := gzip.NewReader(src)
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	return &gzipMembers{src: src, zr: zr}, nil
}

func (g *gzipMembers) Read(p []byte) (int, error) {
	for {
		n, err := g.zr.Read(p)
		if err != io.EOF {
			return n, err
		}
		if n > 0 {
			return n, nil
		}
		if err := g.zr.Reset(g.src); err != nil {
			return 0, io.EOF // end of data, or trailing padding
		}
		g.zr.Multistream(false)
	}
}

// --- RPM: repodata/repomd.xml and primary.xml ---

type repomd struct {
	Data []struct {
		Type     string `xml:"type,attr"`
		Location struct {
			Href string `xml:"href,attr"`
		} `xml:"location"`
	} `xml:"data"`
}

// primaryHref returns the location of primary.xml in a repomd.xml.
func primaryHref(b []byte) (string, error) {
	var md repomd
	if err := xml.Unmarshal(b, &md); err != nil {
		return "", fmt.Errorf("repomd.xml: %w", err)
	}
	for _, d := range md.Data {
		if d.Type == "primary" {
			return d.Location.Href, nil
		}
	}
	return "", errors.New("repomd.xml has no primary data")
}

type rpmPackage struct {
	Name    string `xml:"name"`
	Arch    string `xml:"arch"`
	Version struct {
		Epoch string `xml:"epoch,attr"`
		Ver   string `xml:"ver,attr"`
		Rel   string `xml:"rel,attr"`
	} `xml:"version"`
}

// parsePrimary streams a primary.xml and keeps binary packages.
func parsePrimary(r io.Reader) (index, error) {
	ix := index{}
	d := xml.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return ix, nil
		}
		if err != nil {
			return nil, fmt.Errorf("primary.xml: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "package" {
			continue
		}
		var p rpmPackage
		if err := d.DecodeElement(&p, &se); err != nil {
			return nil, fmt.Errorf("primary.xml: %w", err)
		}
		if p.Arch == "src" || p.Arch == "nosrc" {
			continue
		}
		ix.add(pkg{Name: p.Name, Arch: p.Arch, Epoch: p.Version.Epoch, Ver: p.Version.Ver, Rel: p.Version.Rel})
	}
}

var rpmHrefRe = regexp.MustCompile(`href="([^"/?]+)\.rpm"`)

// parseRPMListing builds an index from the HTML directory listing of a
// repository, for repositories whose primary.xml the standard library
// cannot decompress. File names carry name, version, release and arch,
// not the epoch.
func parseRPMListing(b []byte) index {
	ix := index{}
	for _, m := range rpmHrefRe.FindAllSubmatch(b, -1) {
		f := string(m[1])
		dot := strings.LastIndexByte(f, '.')
		if dot < 0 {
			continue
		}
		nvr, arch := f[:dot], f[dot+1:]
		if arch == "src" || arch == "nosrc" {
			continue
		}
		i := strings.LastIndexByte(nvr, '-')
		if i < 0 {
			continue
		}
		j := strings.LastIndexByte(nvr[:i], '-')
		if j < 0 {
			continue
		}
		ix.add(pkg{Name: nvr[:j], Ver: nvr[j+1 : i], Rel: nvr[i+1:], Arch: arch})
	}
	return ix
}

// --- Debian: Packages ---

// parsePackages reads a Debian Packages file.
func parsePackages(r io.Reader) (index, error) {
	ix := index{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var cur pkg
	var have bool
	var last string
	flush := func() {
		if have && cur.Name != "" {
			ix.add(cur)
		}
		cur, have, last = pkg{}, false, ""
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last == "Depends" || last == "Pre-Depends" {
				cur.Deps = append(cur.Deps, parseDeps(line)...)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		last = k
		have = true
		switch k {
		case "Package":
			cur.Name = v
		case "Architecture":
			cur.Arch = v
		case "Version":
			cur.Epoch, cur.Ver, cur.Rel = splitDebVersion(v)
		case "Depends", "Pre-Depends":
			cur.Deps = append(cur.Deps, parseDeps(v)...)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("Packages: %w", err)
	}
	flush()
	return ix, nil
}

// splitDebVersion splits "[epoch:]upstream[-revision]" at the last hyphen.
func splitDebVersion(v string) (epoch, upstream, revision string) {
	if e, rest, ok := strings.Cut(v, ":"); ok {
		epoch, v = e, rest
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

// parseDeps keeps the "name (= version)" alternatives of a Depends value.
func parseDeps(v string) []dep {
	var out []dep
	for _, group := range strings.Split(v, ",") {
		for _, alt := range strings.Split(group, "|") {
			alt = strings.TrimSpace(alt)
			name, rest, ok := strings.Cut(alt, "(")
			if !ok {
				continue
			}
			rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ")"))
			if !strings.HasPrefix(rest, "=") {
				continue
			}
			name = strings.TrimSpace(name)
			if i := strings.IndexByte(name, ':'); i >= 0 { // "pkg:any"
				name = name[:i]
			}
			out = append(out, dep{Name: name, Version: strings.TrimSpace(rest[1:])})
		}
	}
	return out
}

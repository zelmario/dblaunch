package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// alisqlAPI lists AliSQL's GitHub releases. AliSQL ships no package
// repository: each release has a generic Linux tarball per architecture.
const alisqlAPI = "https://api.github.com/repos/alibaba/AliSQL/releases?per_page=100"

// alisqlAsset matches a release tarball: alisql-8.0.44-3-linux-glibc2.17-x86_64.tar.xz.
var alisqlAsset = regexp.MustCompile(`^alisql-(\d+\.\d+\.\d+-\d+)-linux-glibc[0-9.]+-(x86_64|aarch64)\.tar\.xz$`)

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// alisqlOS lists the OSes that run the tarballs. They link the system
// OpenSSL 1.0 (libssl.so.10) and ncurses 5: EL7 ships them, EL8 has them
// in compat-openssl10 and ncurses-compat-libs, newer EL, Debian and
// Ubuntu have neither.
var alisqlOS = map[string]bool{"el7": true, "el8": true}

func alisqlReleases(g *generator, t target) ([]catalog.Release, error) {
	if !alisqlOS[t.OS] {
		return nil, nil
	}
	b, err := g.f.get(alisqlAPI)
	if err != nil {
		return nil, fmt.Errorf("alisql releases: %w", err)
	}
	return parseAlisqlReleases(b, t)
}

func parseAlisqlReleases(b []byte, t target) ([]catalog.Release, error) {
	var rels []githubRelease
	if err := json.Unmarshal(b, &rels); err != nil {
		return nil, fmt.Errorf("alisql releases: %w", err)
	}
	var out []catalog.Release
	for _, r := range rels {
		if r.Draft || r.Prerelease {
			continue
		}
		for _, a := range r.Assets {
			m := alisqlAsset.FindStringSubmatch(a.Name)
			if m == nil || m[2] != t.Arch {
				continue
			}
			out = append(out, catalog.Release{
				Version: m[1], Series: seriesN(2)(m[1]), OS: t.OS, Arch: t.Arch,
				Repo: catalog.Repo{Kind: "tarball", Name: "alisql-" + m[1], BaseURL: a.URL},
				// The tarball unpacks to this directory.
				Packages: []string{strings.TrimSuffix(a.Name, ".tar.xz")},
			})
		}
	}
	return out, nil
}

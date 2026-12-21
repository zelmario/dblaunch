package images

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// Install is what one component needs in its node image: a vendor
// repository, exact packages, and commands that run after the install
// (for example initializing a data directory, so deploys skip it).
type Install struct {
	Repo catalog.Repo
	// Repos are other repositories the packages depend on.
	Repos    []catalog.Repo
	Packages []string
	Post     []string
	// EPEL marks packages that need EPEL on EL (for example libssh2,
	// which pgBackRest links).
	EPEL bool
	// Stages are images built once and copied into the node image, for
	// software that comes as a large download rather than packages: every
	// node image that needs it, on any OS, reuses the same download.
	Stages []Stage
}

// Stage is an image whose Paths are copied into node images.
type Stage struct {
	Tag        string
	Dockerfile string
	Paths      []string
}

var repoID = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// ProductDockerfile returns the Dockerfile of a node image: the base image
// of the OS, then one layer per repository, then one install layer. Nodes
// with the same OS and packages get the same Dockerfile, so the same tag.
func ProductDockerfile(o OS, base string, installs []Install) string {
	return LayerDockerfile(o, base, installs, nil)
}

// RepoKey identifies a repository by where it points, whatever its name.
func RepoKey(r catalog.Repo) string {
	return r.Kind + "|" + strings.TrimSuffix(r.BaseURL, "/") + "|" + r.Suite + "|" + r.Comps
}

// LayerDockerfile is ProductDockerfile on top of an image that already
// declares the repositories in present (by RepoKey): those are not
// declared again, and the ones this layer declares are added to present.
// A nil present means none.
func LayerDockerfile(o OS, base string, installs []Install, present map[string]bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# syntax=docker/dockerfile:1\nFROM %s\n", base)
	repos := map[string]catalog.Repo{}
	optional := map[string]bool{}
	var pkgs, post, copies []string
	epel := false
	for _, in := range installs {
		epel = epel || in.EPEL
		for _, st := range in.Stages {
			for _, p := range st.Paths {
				copies = append(copies, fmt.Sprintf("COPY --from=%s %s %s\n", st.Tag, p, p))
			}
		}
		for _, r := range in.Repos {
			if r.Name != "" {
				repos[r.Name] = r
				optional[r.Name] = true
			}
		}
		if in.Repo.Name != "" {
			repos[in.Repo.Name] = in.Repo
			optional[in.Repo.Name] = false
		}
		pkgs = append(pkgs, in.Packages...)
		post = append(post, in.Post...)
	}
	names := make([]string, 0, len(repos))
	for n := range repos {
		names = append(names, n)
	}
	sort.Strings(names)
	// One entry per repository: apt refuses the same source listed twice
	// with different keyrings (ppg-17 for ppg and again for Patroni).
	byURL := map[string]string{}
	kept := names[:0]
	for _, n := range names {
		r := repos[n]
		k := RepoKey(r)
		if present[k] {
			delete(repos, n) // declared by the image below
			continue
		}
		if first, ok := byURL[k]; ok {
			optional[first] = optional[first] && optional[n]
			delete(repos, n)
			continue
		}
		byURL[k] = n
		kept = append(kept, n)
	}
	names = kept
	if present != nil {
		for _, n := range names {
			present[RepoKey(repos[n])] = true
		}
	}
	modules := map[string]bool{}
	for _, n := range names {
		r := repos[n]
		id := "dblaunch-" + repoID.ReplaceAllString(r.Name, "-")
		switch r.Kind {
		case "rpm":
			gpg := "gpgcheck=0"
			if r.GPGKey != "" {
				gpg = "gpgcheck=1\\ngpgkey=" + r.GPGKey
			}
			if optional[r.Name] {
				// A dependency repository may not exist for every OS.
				gpg += "\\nskip_if_unavailable=1"
			}
			dir := "/etc/yum.repos.d"
			if o.Family == FamilySUSE {
				dir = "/etc/zypp/repos.d" // same ini format
			} else {
				// Vendor packages must not be hidden by the OS's module
				// streams (EL8 hides MariaDB-server behind the mariadb
				// module, for example).
				gpg += "\\nmodule_hotfixes=1"
			}
			fmt.Fprintf(&b, "RUN printf '[%s]\\nname=%s\\nbaseurl=%s\\nenabled=1\\n%s\\n' > %s/%s.repo\n",
				id, r.Name, r.BaseURL, gpg, dir, id)
			if r.Module != "" {
				modules[r.Module] = true
			}
		case "deb":
			if optional[r.Name] {
				// Only when the suite exists: apt fails on a missing one.
				kr := "/usr/share/keyrings/" + id + ".gpg"
				fmt.Fprintf(&b, "RUN if curl -fsI %[4]s/dists/%[5]s/Release >/dev/null; then curl -fsSL %[1]s | gpg --dearmor > %[2]s && \\\n"+
					"    echo 'deb [signed-by=%[2]s] %[4]s %[5]s %[6]s' > /etc/apt/sources.list.d/%[3]s.list; fi\n",
					r.GPGKey, kr, id, r.BaseURL, r.Suite, r.Comps)
				continue
			}
			kr := "/usr/share/keyrings/" + id + ".gpg"
			fmt.Fprintf(&b, "RUN curl -fsSL %s | gpg --dearmor > %s && \\\n"+
				"    echo 'deb [signed-by=%s] %s %s %s' > /etc/apt/sources.list.d/%s.list\n",
				r.GPGKey, kr, kr, r.BaseURL, r.Suite, r.Comps, id)
		}
	}
	if epel && o.Family == FamilyEL {
		pm := "dnf"
		if o.Name == "el7" {
			pm = "yum"
		}
		fmt.Fprintf(&b, "RUN --mount=type=cache,target=/var/cache/%[1]s,sharing=locked \\\n    %[1]s -y --setopt=keepcache=1 install epel-release\n", pm)
	}
	if len(pkgs) > 0 {
		pk := strings.Join(pkgs, " ")
		switch o.Family {
		case FamilyEL:
			pm := "dnf"
			if o.Name == "el7" {
				pm = "yum"
			}
			var mods []string
			for m := range modules {
				mods = append(mods, m)
			}
			sort.Strings(mods)
			disable := ""
			if pm == "dnf" && len(mods) > 0 {
				// The OS ships its own module streams of these products.
				disable = fmt.Sprintf("(dnf -y -q module disable %s 2>/dev/null || true) && \\\n    ", strings.Join(mods, " "))
			}
			if pm == "dnf" && (o.Name == "el8" || o.Name == "el9") {
				// The dnf cache is shared by every build on the host and
				// locked while in use, so node images that install on
				// different parents (pmm-client next to five databases)
				// waited for each other's whole install. Only the
				// download holds the shared cache: it goes to a directory
				// of this layer's own, and the install runs from there
				// with no lock. dnf takes packages already in the shared
				// cache from it, so each is downloaded once per host.
				sum := sha256.Sum256([]byte(o.Name + "|" + base + "|" + pk))
				own := "dblaunch-pkgs-" + hex.EncodeToString(sum[:8])
				// One dnf cache per vendor repository: installs from
				// different vendors download at the same time, and the
				// ones from the same repository (pmm-client on every
				// node) share their packages.
				var keys []string
				for _, in := range installs {
					if in.Repo.BaseURL != "" {
						keys = append(keys, RepoKey(in.Repo))
					}
				}
				sort.Strings(keys)
				rs := sha256.Sum256([]byte(o.Name + "|" + strings.Join(keys, ",")))
				cacheID := "dblaunch-dnf-" + hex.EncodeToString(rs[:8])
				fmt.Fprintf(&b, "RUN --mount=type=cache,id=%s,target=/var/cache/dnf,sharing=locked \\\n", cacheID)
				fmt.Fprintf(&b, ""+
					"    --mount=type=cache,id=%[3]s,target=/var/tmp/dblaunch-pkgs,sharing=locked \\\n"+
					"    %[2]srm -rf /var/tmp/dblaunch-pkgs/* && dnf -y --setopt=keepcache=1 install --downloadonly --downloaddir=/var/tmp/dblaunch-pkgs %[1]s\n", pk, disable, own)
				fmt.Fprintf(&b, "RUN --mount=type=cache,id=%[1]s,target=/var/tmp/dblaunch-pkgs,sharing=locked \\\n"+
					"    if ls /var/tmp/dblaunch-pkgs/*.rpm >/dev/null 2>&1; then PERCONA_TELEMETRY_DISABLE=1 dnf -y --disablerepo='*' install /var/tmp/dblaunch-pkgs/*.rpm; fi && \\\n"+
					"    rm -rf /var/tmp/dblaunch-pkgs/*\n", own)
				break
			}
			fmt.Fprintf(&b, "RUN --mount=type=cache,target=/var/cache/%[1]s,sharing=locked \\\n"+
				"    %[3]sPERCONA_TELEMETRY_DISABLE=1 %[1]s -y --setopt=keepcache=1 install %[2]s\n", pm, pk, disable)
		case FamilyDebian:
			fmt.Fprintf(&b, "RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \\\n"+
				"    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \\\n"+
				"    apt-get update -q && PERCONA_TELEMETRY_DISABLE=1 DEBIAN_FRONTEND=noninteractive apt-get install -y -q %s\n", pk)
		case FamilySUSE:
			fmt.Fprintf(&b, "RUN zypper -n --gpg-auto-import-keys install %s && zypper clean -a\n", pk)
		}
	}
	for _, c := range copies {
		b.WriteString(c)
	}
	for _, p := range post {
		fmt.Fprintf(&b, "RUN %s\n", p)
	}
	return b.String()
}

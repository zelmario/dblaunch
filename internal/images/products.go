package images

import (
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
}

var repoID = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// ProductDockerfile returns the Dockerfile of a node image: the base image
// of the OS, then one layer per repository, then one install layer. Nodes
// with the same OS and packages get the same Dockerfile, so the same tag.
func ProductDockerfile(o OS, base string, installs []Install) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# syntax=docker/dockerfile:1\nFROM %s\n", base)
	repos := map[string]catalog.Repo{}
	var pkgs, post []string
	for _, in := range installs {
		for _, r := range append([]catalog.Repo{in.Repo}, in.Repos...) {
			if r.Name != "" {
				repos[r.Name] = r
			}
		}
		pkgs = append(pkgs, in.Packages...)
		post = append(post, in.Post...)
	}
	names := make([]string, 0, len(repos))
	for n := range repos {
		names = append(names, n)
	}
	sort.Strings(names)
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
			fmt.Fprintf(&b, "RUN printf '[%s]\\nname=%s\\nbaseurl=%s\\nenabled=1\\n%s\\n' > /etc/yum.repos.d/%s.repo\n",
				id, r.Name, r.BaseURL, gpg, id)
			if r.Module != "" {
				modules[r.Module] = true
			}
		case "deb":
			kr := "/usr/share/keyrings/" + id + ".gpg"
			fmt.Fprintf(&b, "RUN curl -fsSL %s | gpg --dearmor > %s && \\\n"+
				"    echo 'deb [signed-by=%s] %s %s %s' > /etc/apt/sources.list.d/%s.list\n",
				r.GPGKey, kr, kr, r.BaseURL, r.Suite, r.Comps, id)
		}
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
	for _, p := range post {
		fmt.Fprintf(&b, "RUN %s\n", p)
	}
	return b.String()
}

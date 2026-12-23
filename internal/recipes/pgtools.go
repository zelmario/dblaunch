package recipes

import (
	"context"
	"fmt"
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/plan"
)

// toolInstall returns the packages of a PostgreSQL tool (Patroni,
// pgBackRest, PgBouncer, Barman) and the extra repositories they need.
// The plan resolves every tool to an exact build in the catalogue, so the
// version the summary shows is the one installed. The release names the
// first repository that has the build; it is added next to the node's own
// repository, which may not keep that build.
func toolInstall(c *plan.Component, pkgs ...string) ([]string, []catalog.Repo) {
	r := c.Release
	if r == nil {
		return pkgs, nil // no catalogue entry: the repository's newest build
	}
	repos := []catalog.Repo{r.Repo}
	if r.Repo.Kind == "deb" && strings.HasSuffix(r.Repo.Name, "-archive") {
		// An apt archive holds old builds only; their dependencies may be
		// in the live repository.
		live := r.Repo
		live.Name = strings.TrimSuffix(r.Repo.Name, "-archive")
		live.BaseURL = strings.Replace(r.Repo.BaseURL, "apt-archive.", "apt.", 1)
		live.Suite = strings.TrimSuffix(r.Repo.Suite, "-archive")
		repos = append(repos, live)
	}
	return r.Packages, repos
}

// VersionCheck proves a component runs the build the plan resolved, for
// every product of the catalogue: the summary shows that version, and an
// engineer may tell a customer they tested on it. Before this check,
// patroni:4.0.6 installed Patroni 4.1.5 and nothing noticed.
func VersionCheck(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	r := c.Release
	if r == nil || len(r.Packages) == 0 {
		return nil
	}
	if r.Repo.Kind == "tarball" {
		// AliSQL: no package, the server reports its version.
		v, _, _ := strings.Cut(r.Version, "-")
		return []Check{{Name: fmt.Sprintf("%s %s is the build installed", c.Keyword, r.Version), Run: func(ctx context.Context) error {
			out, err := x.Exec(ctx, n.Name, "mysqld --version")
			if err != nil {
				return err
			}
			if !strings.Contains(out, " "+v) && !strings.Contains(out, " "+v+"-") {
				return fmt.Errorf("mysqld reports %q, not %s", strings.TrimSpace(out), v)
			}
			return nil
		}}}
	}
	if r.PackageVersion == "" {
		return nil
	}
	spec, want := r.Packages[0], r.PackageVersion
	name, _, deb := strings.Cut(spec, "=")
	query := "dpkg-query -W -f '${Version}\\n' " + shellQuote(name)
	if !deb {
		i := strings.Index(spec, "-"+want)
		if i <= 0 {
			return nil
		}
		name = spec[:i]
		query = "rpm -q --qf '%|EPOCH?{%{EPOCH}:}:{}|%{VERSION}-%{RELEASE}\\n' " + shellQuote(name)
	}
	return []Check{{Name: fmt.Sprintf("%s %s is the build installed", name, r.Version), Run: func(ctx context.Context) error {
		out, err := x.Exec(ctx, n.Name, query)
		if err != nil {
			return fmt.Errorf("%s is not installed", name)
		}
		// An explicit epoch 0 (ClickHouse) is the same as none.
		norm := func(v string) string { return strings.TrimPrefix(v, "0:") }
		for _, l := range strings.Fields(out) {
			if norm(l) == norm(want) {
				return nil
			}
		}
		return fmt.Errorf("%s %s is installed, not %s", name, strings.Join(strings.Fields(out), ", "), want)
	}}}
}

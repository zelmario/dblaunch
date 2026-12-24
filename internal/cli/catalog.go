package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/catalog/builtin"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
)

// dataDir is where dbLaunch keeps its catalogue: $DBLAUNCH_HOME, else
// $XDG_DATA_HOME/dblaunch, else ~/.local/share/dblaunch.
func dataDir() string {
	if d := os.Getenv("DBLAUNCH_HOME"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "dblaunch")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".dblaunch"
	}
	return filepath.Join(h, ".local", "share", "dblaunch")
}

func catalogPath() string { return filepath.Join(dataDir(), "catalog.json.gz") }

// DefaultCatalogURL is where update downloads the catalogue from. It is
// regenerated from the vendor repositories and published with each build.
// DBLAUNCH_CATALOG_URL overrides it (an https URL or a local file).
const DefaultCatalogURL = "https://github.com/zelmario/dblaunch/releases/download/catalog/catalog.json.gz"

// loadCatalog returns the newest of the downloaded catalogue and the one
// built into the binary.
func loadCatalog() (*catalog.Catalog, error) {
	embedded, err := builtin.Load()
	if err != nil {
		return nil, fmt.Errorf("built-in catalogue: %w", err)
	}
	c, err := catalog.Load(catalogPath())
	if err != nil || !c.Generated.After(embedded.Generated) {
		return embedded, nil
	}
	return c, nil
}

func updateCmd(g *globals) *cobra.Command {
	var catalogOnly bool
	c := &cobra.Command{
		Use:   "update",
		Short: "Update the version catalogue and the dblaunch binary",
		Long: `Download the newest version catalogue, so deploys can use releases
published after this dblaunch build, then replace the dblaunch binary with
the newest release when there is one. The archive is checked against the
release's checksums.txt and the new binary must run before it replaces
this one. --catalog-only leaves the binary alone.`,
		Args: cobra.MaximumNArgs(1), // anydbver accepted a program name here
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			res := map[string]any{}
			if err := updateCatalog(ctx, g, res); err != nil {
				return err
			}
			if !catalogOnly {
				updateBinary(ctx, g, res)
			}
			if g.json {
				return g.printJSON(res)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&catalogOnly, "catalog-only", false, "update the version catalogue, not the binary")
	return c
}

func updateCatalog(ctx context.Context, g *globals, res map[string]any) error {
	src := os.Getenv("DBLAUNCH_CATALOG_URL")
	if src == "" {
		src = DefaultCatalogURL
	}
	current, _ := loadCatalog()
	cat, err := fetchCatalog(ctx, src)
	if err != nil {
		msg := fmt.Sprintf("Error: could not download the version catalogue: %v", err)
		if current != nil {
			msg += fmt.Sprintf("\n  Deploys keep using the catalogue generated %s.", current.Generated.Format("2006-01-02"))
		}
		return exitf(plan.CodeError, "%s", msg)
	}
	n := 0
	for _, p := range cat.Products {
		n += len(p.Releases)
	}
	if current != nil && !cat.Generated.After(current.Generated) {
		res["updated"], res["generated"] = false, current.Generated
		if !g.json {
			fmt.Fprintf(g.stdout, "The version catalogue is up to date (generated %s).\n", current.Generated.Format("2006-01-02 15:04 MST"))
		}
		return nil
	}
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return err
	}
	if err := cat.Save(catalogPath()); err != nil {
		return err
	}
	res["updated"], res["generated"], res["products"], res["releases"] = true, cat.Generated, len(cat.Products), n
	if !g.json {
		fmt.Fprintf(g.stdout, "Version catalogue updated: %d products, %d releases, generated %s.\n",
			len(cat.Products), n, cat.Generated.Format("2006-01-02 15:04 MST"))
	}
	return nil
}

// updateBinary replaces this binary with the newest release. A failure is
// reported, not fatal: the catalogue is already updated.
func updateBinary(ctx context.Context, g *globals, res map[string]any) {
	cur := strings.TrimPrefix(Version, "v")
	if Version == "dev" || os.Getenv("DBLAUNCH_NO_RELEASE_CHECK") != "" {
		return // a development build, or tests: keep the binary
	}
	tag, _, err := latestRelease(ctx)
	if err != nil {
		res["binary_error"] = err.Error()
		if !g.json {
			fmt.Fprintf(g.stderr, "Warning: could not check for a new dblaunch release: %v\n", err)
		}
		return
	}
	if !newerVersion(tag, Version) {
		res["binary"] = cur
		if !g.json {
			fmt.Fprintf(g.stdout, "dblaunch %s is the newest release.\n", cur)
		}
		return
	}
	if !g.json {
		fmt.Fprintf(g.stdout, "Updating dblaunch %s to %s...\n", cur, strings.TrimPrefix(tag, "v"))
	}
	got, err := selfUpdate(ctx, tag)
	if err != nil {
		res["binary_error"] = err.Error()
		if !g.json {
			fmt.Fprintf(g.stderr, "Warning: could not replace the binary: %v\n  Install %s with:\n  curl -fsSL %s | sh\n", err, tag, InstallScriptURL)
		}
		return
	}
	res["binary"], res["binary_updated_from"] = strings.TrimPrefix(tag, "v"), cur
	if !g.json {
		fmt.Fprintf(g.stdout, "Installed %s.\n", got)
	}
}

func fetchCatalog(ctx context.Context, src string) (*catalog.Catalog, error) {
	if !strings.HasPrefix(src, "https://") && !strings.HasPrefix(src, "http://") {
		return catalog.Load(src)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", src, resp.Status)
	}
	tmp, err := os.CreateTemp("", "dblaunch-catalog-*"+filepath.Ext(src))
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		return nil, err
	}
	tmp.Close()
	return catalog.Load(tmp.Name())
}

func versionsCmd(g *globals) *cobra.Command {
	var osName, arch string
	var latest, all bool
	c := &cobra.Command{
		Use:   "versions [software]",
		Short: "List the versions dblaunch can deploy",
		Long: `List the versions dblaunch can deploy, end-of-life series included.

  dblaunch versions              # every product, with its newest version
  dblaunch versions psmdb        # every PSMDB version, one line per series
  dblaunch versions psmdb --latest
  dblaunch versions pg --os el9
  dblaunch versions ps --all     # each version with the OS and arch it exists for
  dblaunch --json versions ps    # machine-readable`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Docker and Go call them amd64 and arm64; the catalogue keeps
			// the package names.
			switch arch {
			case "amd64":
				arch = "x86_64"
			case "arm64":
				arch = "aarch64"
			}
			cat, err := loadCatalog()
			if err != nil {
				return err
			}
			if len(args) == 0 && !g.json {
				return versionsOverview(g, cat, osName, arch)
			}
			var names []string
			if len(args) == 1 {
				k, ok := keywords.Lookup(args[0])
				if !ok {
					return exitf(plan.CodeUnknownKeyword, "Error: unknown keyword %q\n  Run 'dblaunch deploy help keywords' to list valid keywords.", args[0])
				}
				if _, ok := cat.Products[k.Name]; !ok {
					if fr, ok := recipes.LookupFast(k.Name); ok && fr.Image != "" {
						fmt.Fprintf(g.stdout, "%s runs from the image %s: any of its tags works, for example %s:%s.\nTags: https://hub.docker.com/r/%s/tags\n",
							k.Name, fr.Image, args[0], orLatest(fr.DefaultTag), fr.Image)
						return nil
					}
					return exitf(plan.CodeUnknownVersion, "Error: %s has no version list: see dblaunch deploy help %s", k.Name, k.Name)
				}
				names = []string{k.Name}
			} else {
				for _, k := range keywords.All() {
					if _, ok := cat.Products[k.Name]; ok {
						names = append(names, k.Name)
					}
				}
			}
			var out []versionRow
			for _, name := range names {
				rows, err := versionRows(cat, name, osName, arch, latest)
				if err != nil {
					return exitf(plan.CodeUnknownVersion, "Error: %v", err)
				}
				out = append(out, rows...)
			}
			if g.json {
				if out == nil {
					out = []versionRow{}
				}
				return g.printJSON(out)
			}
			p, _ := cat.Product(names[0])
			if all {
				return printVersionsAll(g, p, out, osName, arch)
			}
			return printVersionsBySeries(g, p, out, osName, arch)
		},
	}
	c.Flags().StringVar(&osName, "os", "", "only versions for this OS (el9, jammy, ...)")
	c.Flags().StringVar(&arch, "arch", "", "only versions for this architecture (x86_64, aarch64)")
	c.Flags().BoolVar(&latest, "latest", false, "only the newest version of each series")
	c.Flags().BoolVar(&all, "all", false, "each version with the OS and architectures it exists for")
	return c
}

// versionRow is one version of a product, with every platform it has.
type versionRow struct {
	Keyword   string   `json:"keyword"`
	Version   string   `json:"version"`
	Series    string   `json:"series"`
	Status    string   `json:"status"`
	Platforms []string `json:"platforms"` // os/arch
}

// versionRows returns a product's versions, newest first (the catalogue
// keeps releases sorted), one row per version with its platforms.
func versionRows(cat *catalog.Catalog, name, osName, arch string, latest bool) ([]versionRow, error) {
	rels, err := cat.Versions(name, osName, arch)
	if err != nil {
		return nil, err
	}
	p, _ := cat.Product(name)
	var rows []versionRow
	idx := map[string]int{}
	seriesSeen := map[string]string{}
	for _, r := range rels {
		if latest {
			if v, ok := seriesSeen[r.Series]; ok && v != r.Version {
				continue
			}
			seriesSeen[r.Series] = r.Version
		}
		i, ok := idx[r.Version]
		if !ok {
			i = len(rows)
			idx[r.Version] = i
			rows = append(rows, versionRow{Keyword: name, Version: r.Version, Series: r.Series, Status: p.SeriesStatus(r.Series)})
		}
		rows[i].Platforms = append(rows[i].Platforms, r.OS+"/"+r.Arch)
	}
	return rows, nil
}

func filterNote(osName, arch string) string {
	n := ""
	if osName != "" {
		n += ", os " + osName
	}
	if arch != "" {
		n += ", arch " + arch
	}
	return n
}

func printVersionsBySeries(g *globals, p *catalog.Product, rows []versionRow, osName, arch string) error {
	fmt.Fprintf(g.stdout, "%s (%s): %d versions%s\n", p.Display, p.Keyword, len(rows), filterNote(osName, arch))
	var order []string
	by := map[string][]string{}
	status := map[string]string{}
	for _, r := range rows {
		if _, ok := by[r.Series]; !ok {
			order = append(order, r.Series)
		}
		by[r.Series] = append(by[r.Series], r.Version)
		status[r.Series] = r.Status
	}
	sort.SliceStable(order, func(i, j int) bool { return catalog.CompareVersions(order[i], order[j]) > 0 })
	tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
	for _, s := range order {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", s, status[s], strings.Join(by[s], "  "))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	// The example is the series an unpinned deploy picks: lts, else ga.
	pick := ""
	for _, want := range []string{"lts", "ga"} {
		for _, s := range order {
			if pick == "" && status[s] == want {
				pick = s
			}
		}
	}
	if pick != "" {
		fmt.Fprintf(g.stdout, "\nDeploy a series with %s:%s (its newest release for the node's OS), or one version with %s:%s.\n",
			p.Keyword, pick, p.Keyword, by[pick][0])
	}
	return nil
}

func printVersionsAll(g *globals, p *catalog.Product, rows []versionRow, osName, arch string) error {
	fmt.Fprintf(g.stdout, "%s (%s): %d versions%s\n", p.Display, p.Keyword, len(rows), filterNote(osName, arch))
	tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", r.Version, r.Status, strings.Join(r.Platforms, " "))
	}
	return tw.Flush()
}

func versionsOverview(g *globals, cat *catalog.Catalog, osName, arch string) error {
	tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SOFTWARE\tKEYWORD\tVERSIONS\tSERIES\tNEWEST")
	for _, k := range keywords.All() {
		p, ok := cat.Products[k.Name]
		if !ok {
			continue
		}
		rows, err := versionRows(cat, k.Name, osName, arch, false)
		if err != nil || len(rows) == 0 {
			continue
		}
		series := map[string]bool{}
		for _, r := range rows {
			series[r.Series] = true
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\n", p.Display, k.Name, len(rows), len(series), rows[0].Version)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(g.stdout, "\nRun 'dblaunch versions <keyword>' for every version (for example dblaunch versions pg).")
	return nil
}

// InstallScriptURL installs or updates the dblaunch binary.
const InstallScriptURL = "https://raw.githubusercontent.com/zelmario/dblaunch/main/install.sh"

// LatestReleaseURL answers with the newest dblaunch release.
const LatestReleaseURL = "https://api.github.com/repos/zelmario/dblaunch/releases/latest"

// latestRelease returns the tag and page of the newest dblaunch release.
func latestRelease(ctx context.Context) (tag, url string, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, LatestReleaseURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("%s: %s", LatestReleaseURL, resp.Status)
	}
	var rel struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", "", err
	}
	return rel.Tag, rel.URL, nil
}

// newerVersion reports whether tag a is a later release than b. Both are
// MAJOR.MINOR.PATCH, with or without a leading v; anything else is never newer.
func newerVersion(a, b string) bool {
	parse := func(v string) ([3]int, bool) {
		var n [3]int
		v = strings.TrimPrefix(v, "v")
		if i := strings.IndexAny(v, "-+"); i >= 0 {
			v = v[:i]
		}
		parts := strings.Split(v, ".")
		if len(parts) != 3 {
			return n, false
		}
		for i, p := range parts {
			x, err := strconv.Atoi(p)
			if err != nil {
				return n, false
			}
			n[i] = x
		}
		return n, true
	}
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func orLatest(tag string) string {
	if tag == "" {
		return "latest"
	}
	return tag
}

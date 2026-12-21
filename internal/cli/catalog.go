package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/catalog/builtin"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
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
	return &cobra.Command{
		Use:   "update",
		Short: "Download the newest version catalogue",
		Long: `Download the newest version catalogue, so deploys can use releases
published after this dblaunch build. Without it, dblaunch uses the
catalogue built into the binary.`,
		Args: cobra.MaximumNArgs(1), // anydbver accepted a program name here
		RunE: func(cmd *cobra.Command, args []string) error {
			src := os.Getenv("DBLAUNCH_CATALOG_URL")
			if src == "" {
				src = DefaultCatalogURL
			}
			current, _ := loadCatalog()
			cat, err := fetchCatalog(cmd.Context(), src)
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
				if g.json {
					return g.printJSON(map[string]any{"updated": false, "generated": current.Generated})
				}
				fmt.Fprintf(g.stdout, "The version catalogue is up to date (generated %s).\n", current.Generated.Format("2006-01-02 15:04 MST"))
				noteNewRelease(cmd.Context(), g)
				return nil
			}
			if err := os.MkdirAll(dataDir(), 0o755); err != nil {
				return err
			}
			if err := cat.Save(catalogPath()); err != nil {
				return err
			}
			if g.json {
				return g.printJSON(map[string]any{"updated": true, "generated": cat.Generated,
					"products": len(cat.Products), "releases": n})
			}
			fmt.Fprintf(g.stdout, "Version catalogue updated: %d products, %d releases, generated %s.\n",
				len(cat.Products), n, cat.Generated.Format("2006-01-02 15:04 MST"))
			noteNewRelease(cmd.Context(), g)
			return nil
		},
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
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cat, err := loadCatalog()
			if err != nil {
				return err
			}
			var names []string
			if len(args) == 1 {
				k, ok := keywords.Lookup(args[0])
				if !ok {
					return exitf(plan.CodeUnknownKeyword, "Error: unknown keyword %q\n  Run 'dblaunch deploy help keywords' to list valid keywords.", args[0])
				}
				names = []string{k.Name}
			} else {
				for _, k := range keywords.All() {
					if _, ok := cat.Products[k.Name]; ok {
						names = append(names, k.Name)
					}
				}
			}
			type row struct {
				Keyword string `json:"keyword"`
				Version string `json:"version"`
				Series  string `json:"series"`
				Status  string `json:"status"`
				OS      string `json:"os"`
				Arch    string `json:"arch"`
			}
			rows := []row{}
			for _, name := range names {
				rels, err := cat.Versions(name, osName, arch)
				if err != nil {
					return exitf(plan.CodeUnknownVersion, "Error: %v", err)
				}
				p, _ := cat.Product(name)
				seen := map[string]bool{}
				for _, r := range rels {
					st := p.SeriesStatus(r.Series)
					if st == "eol" && !all {
						continue
					}
					key := r.Version
					if latest {
						key = r.Series
					}
					if osName == "" || arch == "" {
						key += "|" + r.OS + "|" + r.Arch
					}
					if seen[key] {
						continue
					}
					seen[key] = true
					rows = append(rows, row{name, r.Version, r.Series, st, r.OS, r.Arch})
				}
			}
			if g.json {
				return g.printJSON(rows)
			}
			tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "KEYWORD\tVERSION\tSERIES\tSTATUS\tOS\tARCH")
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Keyword, r.Version, r.Series, r.Status, r.OS, r.Arch)
			}
			return tw.Flush()
		},
	}
	c.Flags().StringVar(&osName, "os", "", "only this OS")
	c.Flags().StringVar(&arch, "arch", "", "only this architecture (x86_64, aarch64)")
	c.Flags().BoolVar(&latest, "latest", false, "only the newest version of each series")
	c.Flags().BoolVar(&all, "all", false, "every version, end of life included")
	return c
}

// LatestReleaseURL answers with the newest dblaunch release.
const LatestReleaseURL = "https://api.github.com/repos/zelmario/dblaunch/releases/latest"

// noteNewRelease tells the user when a newer dblaunch build exists. The
// catalogue brings new database versions; new keywords, options and fixes
// need a new binary. Any failure is silent: update already did its job.
func noteNewRelease(ctx context.Context, g *globals) {
	if Version == "dev" || os.Getenv("DBLAUNCH_NO_RELEASE_CHECK") != "" {
		return
	}
	tag, url, err := latestRelease(ctx)
	if err != nil || !newerVersion(tag, Version) {
		return
	}
	fmt.Fprintf(g.stderr, "dblaunch %s is available (this is %s): %s\n", strings.TrimPrefix(tag, "v"), strings.TrimPrefix(Version, "v"), url)
}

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

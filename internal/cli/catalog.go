package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/catalog"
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

var errNoCatalog = errors.New("no version catalogue: run 'dblaunch update' first")

// loadCatalog reads the installed catalogue. A missing file returns
// errNoCatalog.
func loadCatalog() (*catalog.Catalog, error) {
	c, err := catalog.Load(catalogPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoCatalog
	}
	return c, err
}

func updateCmd(g *globals) *cobra.Command {
	var from string
	c := &cobra.Command{
		Use:   "update",
		Short: "Install the newest version catalogue",
		Long: `Install the version catalogue that deploys resolve versions from.
The source is --from, else $DBLAUNCH_CATALOG_URL: an https URL or a local
file written by dblaunch-catalog.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			src := from
			if src == "" {
				src = os.Getenv("DBLAUNCH_CATALOG_URL")
			}
			if src == "" {
				return exitf(plan.CodeNotConfigured, "Error: no catalogue source\n  Pass --from <url or file>, or set DBLAUNCH_CATALOG_URL.")
			}
			cat, err := fetchCatalog(cmd.Context(), src)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dataDir(), 0o755); err != nil {
				return err
			}
			if err := cat.Save(catalogPath()); err != nil {
				return err
			}
			n := 0
			for _, p := range cat.Products {
				n += len(p.Releases)
			}
			if g.json {
				return g.printJSON(map[string]any{"path": catalogPath(), "generated": cat.Generated,
					"products": len(cat.Products), "releases": n})
			}
			fmt.Fprintf(g.stdout, "Catalogue installed: %d products, %d releases, generated %s\n",
				len(cat.Products), n, cat.Generated)
			return nil
		},
	}
	c.Flags().StringVar(&from, "from", "", "catalogue URL or file")
	return c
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
				return exitf(plan.CodeNotConfigured, "Error: %v", err)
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

package catalog

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Load reads a catalogue file. A path ending in ".gz" is decompressed.
func Load(path string) (*Catalog, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("catalog %s: %w", path, err)
		}
		defer zr.Close()
		r = zr
	}
	c, err := Decode(r)
	if err != nil {
		return nil, fmt.Errorf("catalog %s: %w", path, err)
	}
	return c, nil
}

// Decode reads a catalogue from JSON and checks its schema version.
func Decode(r io.Reader) (*Catalog, error) {
	var c Catalog
	if err := json.NewDecoder(r).Decode(&c); err != nil {
		return nil, err
	}
	if c.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("schema version %d, this dblaunch reads version %d", c.SchemaVersion, SchemaVersion)
	}
	if c.Products == nil {
		c.Products = map[string]*Product{}
	}
	for k, p := range c.Products {
		if p == nil {
			return nil, fmt.Errorf("product %q is null", k)
		}
		if p.Keyword == "" {
			p.Keyword = k
		}
	}
	return &c, nil
}

// Save writes the catalogue to path, gzip compressed when the path ends in
// ".gz". Releases are sorted (newest version first, then OS and arch) so
// two runs over the same metadata produce the same file.
func (c *Catalog) Save(path string) error {
	c.Sort()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".catalog-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	var w io.Writer = tmp
	var zw *gzip.Writer
	if strings.HasSuffix(path, ".gz") {
		zw, _ = gzip.NewWriterLevel(tmp, gzip.BestCompression)
		w = zw
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	if err := enc.Encode(c); err != nil {
		tmp.Close()
		return err
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Sort puts series and releases of every product in a stable order:
// newest first.
func (c *Catalog) Sort() {
	for _, p := range c.Products {
		sort.SliceStable(p.Series, func(i, j int) bool {
			return CompareVersions(p.Series[i].Name, p.Series[j].Name) > 0
		})
		sort.SliceStable(p.Releases, func(i, j int) bool {
			a, b := p.Releases[i], p.Releases[j]
			if d := CompareVersions(a.Version, b.Version); d != 0 {
				return d > 0
			}
			if a.OS != b.OS {
				return a.OS < b.OS
			}
			return a.Arch < b.Arch
		})
	}
}

// Package builtin embeds the version catalogue that ships with the binary,
// so a fresh install deploys without downloading anything. Regenerate it
// with:
//
//	go run ./cmd/dblaunch-catalog -o internal/catalog/builtin/catalog.json.gz
package builtin

import (
	"bytes"
	"compress/gzip"
	_ "embed"

	"github.com/zelmario/dblaunch/internal/catalog"
)

//go:embed catalog.json.gz
var data []byte

// Load decodes the embedded catalogue.
func Load() (*catalog.Catalog, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return catalog.Decode(zr)
}

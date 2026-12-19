package catalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed series.json
var curatedSeriesJSON []byte

// CuratedSeries returns the hand-maintained series status table
// (series.json): product keyword to series name to status.
func CuratedSeries() (map[string]map[string]string, error) {
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(curatedSeriesJSON, &raw); err != nil {
		return nil, fmt.Errorf("series.json: %w", err)
	}
	out := map[string]map[string]string{}
	for k, v := range raw {
		if strings.HasPrefix(k, "_") {
			continue
		}
		m := map[string]string{}
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, fmt.Errorf("series.json %s: %w", k, err)
		}
		for s, st := range m {
			switch st {
			case StatusLTS, StatusGA, StatusPreview, StatusEOL:
			default:
				return nil, fmt.Errorf("series.json %s %s: bad status %q", k, s, st)
			}
		}
		out[k] = m
	}
	return out, nil
}

// SeriesStatusFor returns the status of a series that appears in the
// repositories, using the curated table: the listed status when there is
// one; otherwise eol when the series is older than the newest listed one
// and ga when it is newer (or when the product has no curated entry). The
// second result is false when the status was inferred.
func SeriesStatusFor(curated map[string]string, series string) (string, bool) {
	if st, ok := curated[series]; ok {
		return st, true
	}
	newest := ""
	for s := range curated {
		if newest == "" || CompareVersions(s, newest) > 0 {
			newest = s
		}
	}
	if newest != "" && CompareVersions(series, newest) < 0 {
		return StatusEOL, false
	}
	return StatusGA, false
}

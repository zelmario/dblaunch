package recipes

import (
	"fmt"
	"os"
	"strings"

	"github.com/zelmario/dblaunch/internal/plan"
	"gopkg.in/yaml.v3"
)

// opts-file=PATH adds a configuration snippet from a file on the machine
// that runs dblaunch, as anydbver's opts-file does with its configs/
// files: a my.cnf snippet for the MySQL family, YAML merged into
// mongod.conf for MongoDB. plan resolves the path and checks the file.

// readOptsFile returns the snippet, or "" without opts-file.
func readOptsFile(c *plan.Component) (string, error) {
	f := c.Get("opts-file")
	if f == "" {
		return "", nil
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return "", fmt.Errorf("%s: opts-file: %w", c.Keyword, err)
	}
	s := string(b)
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s, nil
}

// withOptsFileCnf appends the snippet to the end of the dbLaunch option
// file a MySQL family configure script writes, after dbLaunch's own
// settings, so the snippet wins where both set an option.
func withOptsFileCnf(script string, c *plan.Component) (string, error) {
	extra, err := readOptsFile(c)
	if err != nil || extra == "" {
		return script, err
	}
	const end = "\nDBLAUNCH_CNF\n"
	if !strings.Contains(script, end) {
		return "", fmt.Errorf("%s: opts-file: no option file in the configure script", c.Keyword)
	}
	return strings.Replace(script, end, "\n# opts-file "+c.Get("opts-file")+"\n"+extra+"DBLAUNCH_CNF\n", 1), nil
}

// mergeMongoYAML merges extra into base, the way anydbver merges with yq:
// maps merge key by key, and any other value in extra replaces base's.
func mergeMongoYAML(base, extra string) (string, error) {
	var b, e map[string]any
	if err := yaml.Unmarshal([]byte(base), &b); err != nil {
		return "", fmt.Errorf("mongod.conf: %w", err)
	}
	if err := yaml.Unmarshal([]byte(extra), &e); err != nil {
		return "", fmt.Errorf("opts-file is not YAML: %w", err)
	}
	if b == nil {
		b = map[string]any{}
	}
	mergeMaps(b, e)
	out, err := yaml.Marshal(b)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func mergeMaps(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeMaps(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

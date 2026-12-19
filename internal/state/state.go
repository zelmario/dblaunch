// Package state records what was deployed in each namespace, so verify,
// deploy --keep and agents know the environment without the original
// command line.
package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Namespace is the saved state of one namespace.
type Namespace struct {
	User      string     `json:"user"`
	Namespace string     `json:"namespace"`
	Deployed  time.Time  `json:"deployed"`
	Command   []string   `json:"command"`
	Plan      *plan.Plan `json:"plan"`
}

// Dir is where namespace files live, under the dbLaunch data directory.
func Dir(dataDir string) string { return filepath.Join(dataDir, "namespaces") }

func path(dataDir string, s docker.Scope) string {
	return filepath.Join(Dir(dataDir), s.User+"-"+s.Namespace+".json")
}

// Save writes the state of a namespace.
func Save(dataDir string, s docker.Scope, ns *Namespace) error {
	if err := os.MkdirAll(Dir(dataDir), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ns, "", "  ")
	if err != nil {
		return err
	}
	tmp := path(dataDir, s) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path(dataDir, s))
}

// ErrNone means nothing was deployed in the namespace by this host.
var ErrNone = errors.New("no deployment recorded for this namespace")

// Load reads the state of a namespace.
func Load(dataDir string, s docker.Scope) (*Namespace, error) {
	b, err := os.ReadFile(path(dataDir, s))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNone
	}
	if err != nil {
		return nil, err
	}
	var ns Namespace
	if err := json.Unmarshal(b, &ns); err != nil {
		return nil, err
	}
	return &ns, nil
}

// Remove forgets a namespace.
func Remove(dataDir string, s docker.Scope) error {
	err := os.Remove(path(dataDir, s))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Merge returns the plan of a deploy with --keep: the new nodes, plus the
// recorded nodes the new plan does not redefine. The second result lists
// the names of those existing nodes.
func Merge(old, new *plan.Plan) (*plan.Plan, []string) {
	if old == nil {
		return new, nil
	}
	have := map[string]bool{}
	for _, n := range new.Nodes {
		have[n.Name] = true
	}
	merged := *new
	merged.Nodes = append([]*plan.Node(nil), new.Nodes...)
	var existing []string
	for _, n := range old.Nodes {
		if !have[n.Name] {
			merged.Nodes = append(merged.Nodes, n)
			existing = append(existing, n.Name)
		}
	}
	sort.Slice(merged.Nodes, func(i, j int) bool { return merged.Nodes[i].Index < merged.Nodes[j].Index })
	return &merged, existing
}

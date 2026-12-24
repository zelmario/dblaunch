// Package recipes turns each component of a plan into image contents and
// configuration steps. Recipes are dbLaunch's own: shell and SQL run in
// the node with docker exec, as steps of the deploy graph.
package recipes

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Ctx is what steps need to reach the deployment.
type Ctx struct {
	Plan  *plan.Plan
	Scope docker.Scope

	mu     sync.Mutex
	shared map[string]string

	// exec replaces node.Exec in tests.
	exec func(ctx context.Context, node, script string) (string, error)
}

// Shared returns the value stored under key for this deploy, calling gen
// the first time. Nodes of one cluster use it to agree on generated ids.
func (x *Ctx) Shared(key string, gen func() string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.shared == nil {
		x.shared = map[string]string{}
	}
	v, ok := x.shared[key]
	if !ok {
		v = gen()
		x.shared[key] = v
	}
	return v
}

// disableUnits disables systemd units one by one. systemd 255 (Ubuntu
// 24.04) does nothing at all when one unit of a list does not exist, which
// left mysql.service enabled to start at boot with the package settings.
func disableUnits(units ...string) string {
	return "for u in " + strings.Join(units, " ") + "; do systemctl disable \"$u\" >/dev/null 2>&1 || true; done"
}

// newUUID returns a random version 4 UUID.
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Container returns the container name of a node.
func (x *Ctx) Container(n string) string { return x.Scope.Container(n) }

// Exec runs a script on a node.
func (x *Ctx) Exec(ctx context.Context, n, script string) (string, error) {
	if x.exec != nil {
		return x.exec(ctx, n, script)
	}
	return node.Exec(ctx, x.Container(n), script)
}

// Node returns a node of the plan by name.
func (x *Ctx) Node(name string) *plan.Node {
	for _, n := range x.Plan.Nodes {
		if n.Name == name {
			return n
		}
	}
	return nil
}

// Recipe deploys one keyword on an OS node.
type Recipe struct {
	// Image returns what the node image needs for the component.
	Image func(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error)
	// Steps adds the configuration steps. Every step depends, directly
	// or not, on BootStep(n.Name).
	Steps func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component)
	// Checks prove a deployed component works; verify runs them.
	Checks func(x *Ctx, n *plan.Node, c *plan.Component) []Check
}

// Check is one proof that part of an environment works.
type Check struct {
	Name string
	Run  func(ctx context.Context) error
	// Timeout replaces verify's 2 minute limit when set.
	Timeout time.Duration
}

var registry = map[string]Recipe{}

func register(keyword string, r Recipe) { registry[keyword] = r }

// Lookup returns the recipe of a keyword.
func Lookup(keyword string) (Recipe, bool) {
	r, ok := registry[keyword]
	return r, ok
}

// BootStep is the step after which a node runs systemd and accepts exec.
func BootStep(n string) string { return n + "/boot" }

// StepID names a component step.
func StepID(n, keyword, phase string) string { return n + "/" + keyword + "/" + phase }

// sqlString quotes s as an SQL string literal.
func sqlString(s string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "'", "''") + "'"
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// waitFor polls check every interval until it succeeds or timeout passes.
func waitFor(ctx context.Context, timeout, interval time.Duration, check func(context.Context) (bool, string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		ok, detail, err := check(ctx)
		if err != nil {
			if ctx.Err() != nil && last != "" {
				// The deadline killed a check in flight: report the wait,
				// not "signal: killed".
				return fmt.Errorf("not ready after %v: %s", timeout, last)
			}
			return err
		}
		if ok {
			return nil
		}
		last = detail
		select {
		case <-ctx.Done():
			return fmt.Errorf("not ready after %v: %s", timeout, last)
		case <-time.After(interval):
		}
	}
}

// hasKeyword reports whether a node runs a component with keyword kw.
func hasKeyword(n *plan.Node, kw string) bool {
	if n == nil {
		return false
	}
	for _, c := range n.Components {
		if c.Keyword == kw {
			return true
		}
	}
	return false
}

package deploy

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
	"github.com/zelmario/dblaunch/internal/windows"
)

// CheckResult is the outcome of one verify check.
type CheckResult struct {
	Node      string        `json:"node"`
	Component string        `json:"component,omitempty"`
	Check     string        `json:"check"`
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
}

// Verify proves a deployed environment works: every node runs systemd,
// and every component passes its recipe's checks. Checks of different
// nodes run in parallel.
func Verify(ctx context.Context, p *plan.Plan, s docker.Scope) []CheckResult {
	x := &recipes.Ctx{Plan: p, Scope: s}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out []CheckResult
	)
	add := func(r CheckResult) {
		mu.Lock()
		out = append(out, r)
		mu.Unlock()
	}
	run := func(n, comp, name string, f func(context.Context) error, timeout ...time.Duration) bool {
		t0 := time.Now()
		limit := 2 * time.Minute
		if len(timeout) > 0 && timeout[0] > 0 {
			limit = timeout[0] // a backup in a fresh cluster pulls its image first
		}
		cctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		err := f(cctx)
		r := CheckResult{Node: n, Component: comp, Check: name, OK: err == nil, Duration: time.Since(t0)}
		if err != nil {
			r.Error = strings.TrimSpace(err.Error())
		}
		add(r)
		return err == nil
	}
	for _, n := range p.Nodes {
		n := n
		wg.Add(1)
		go func() {
			defer wg.Done()
			if n.Provider == plan.ProviderK8s {
				for _, ck := range k8sChecks(s, n) {
					run(n.Name, ck.comp, ck.name, ck.run, ck.timeout)
				}
				return
			}
			if n.Provider == plan.ProviderWindows {
				ok := run(n.Name, "", "Windows answers over SSH", func(ctx context.Context) error {
					_, err := windows.PS(ctx, s.Container(n.Name), "'ok'")
					return err
				})
				if !ok {
					return
				}
				for _, c := range n.Components {
					if r, ok := recipes.LookupWindows(c.Keyword); ok && r.Checks != nil {
						for _, ch := range r.Checks(x, n, c) {
							run(n.Name, c.Keyword, ch.Name, ch.Run, ch.Timeout)
						}
					}
				}
				return
			}
			if n.Provider == plan.ProviderOS {
				ok := run(n.Name, "", "systemd is running", func(ctx context.Context) error {
					out, err := node.Exec(ctx, s.Container(n.Name), "systemctl is-system-running || true")
					if err != nil {
						return err
					}
					if st := strings.TrimSpace(out); st != "running" && st != "degraded" {
						return fmt.Errorf("system state %q", st)
					}
					return nil
				})
				if !ok {
					return
				}
			}
			for _, c := range n.Components {
				var checks []recipes.Check
				if n.Provider == plan.ProviderImage {
					if r, ok := recipes.LookupFast(c.Keyword); ok && r.Checks != nil {
						checks = r.Checks(x, n, c)
					}
				} else {
					checks = recipes.VersionCheck(x, n, c)
					if r, ok := recipes.Lookup(c.Keyword); ok && r.Checks != nil {
						checks = append(checks, r.Checks(x, n, c)...)
					}
				}
				for _, ch := range checks {
					run(n.Name, c.Keyword, ch.Name, ch.Run, ch.Timeout)
				}
			}
		}()
	}
	wg.Wait()
	order := map[string]int{}
	for i, n := range p.Nodes {
		order[n.Name] = i
	}
	sortResults(out, order)
	return out
}

func sortResults(rs []CheckResult, order map[string]int) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && order[rs[j].Node] < order[rs[j-1].Node]; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

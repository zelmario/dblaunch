package deploy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
	"github.com/zelmario/dblaunch/internal/windows"
)

const windowsHostStep = "windows/host"

// windowsDisk returns the cached disk a Windows node starts from: the
// disk of its product, or Windows alone.
func windowsDisk(ctx context.Context, v windows.Version, n *plan.Node) (base, disk string, product *plan.Component, script string, err error) {
	pub, err := windows.EnsureKey(ctx)
	if err != nil {
		return "", "", nil, "", err
	}
	base = windows.BaseVolume(v, pub)
	for _, c := range n.Components {
		r, ok := recipes.LookupWindows(c.Keyword)
		if !ok || r.Disk == nil {
			continue
		}
		name, s, err := r.Disk(ctx, c)
		if err != nil {
			return "", "", nil, "", err
		}
		return base, windows.ProductVolume(v, base, name, s), c, s, nil
	}
	return base, base, nil, "", nil
}

// addWindowsNode adds the steps of a Windows node: the cached disks, the
// node's own copy, the virtual machine, then its components.
func addWindowsNode(g *engine.Graph, x *recipes.Ctx, n *plan.Node, o Options) error {
	v, ok := windows.Lookup(n.OS)
	if !ok {
		return fmt.Errorf("%s: no Windows release %q", n.Name, n.OS)
	}
	products := 0
	for _, c := range n.Components {
		r, ok := recipes.LookupWindows(c.Keyword)
		if !ok {
			return fmt.Errorf("%s: %s on Windows is not supported by this build yet", n.Name, c.Keyword)
		}
		if r.Disk != nil {
			products++
		}
	}
	if products > 1 {
		return fmt.Errorf("%s: a Windows node runs one database for now", n.Name)
	}
	if !g.Has(windowsHostStep) {
		g.Add(engine.Step{ID: windowsHostStep, Deps: []string{"namespace/network"}, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				if err := windows.HostReady(ctx); err != nil {
					return err
				}
				_, err := windows.EnsureKey(ctx)
				return err
			}})
	}
	baseStep := "image/windows-" + v.Name + "-base"
	if !g.Has(baseStep) {
		g.Add(engine.Step{ID: baseStep, Deps: []string{windowsHostStep}, Timeout: 2 * time.Hour,
			Run: func(ctx context.Context) error {
				pub, err := windows.EnsureKey(ctx)
				if err != nil {
					return err
				}
				return windows.EnsureBase(ctx, v, pub)
			}})
	}
	diskStep := baseStep
	for _, c := range n.Components {
		if r, _ := recipes.LookupWindows(c.Keyword); r.Disk != nil {
			diskStep = "image/windows-" + v.Name + "-" + c.Keyword + "-" + strings.ReplaceAll(c.Spec+"-"+releaseVersion(c), "/", "-")
			if !g.Has(diskStep) {
				g.Add(engine.Step{ID: diskStep, Deps: []string{baseStep}, Timeout: 45 * time.Minute,
					Run: func(ctx context.Context) error {
						base, disk, _, script, err := windowsDisk(ctx, v, n)
						if err != nil {
							return err
						}
						return windows.EnsureProduct(ctx, v, base, disk, script)
					}})
			}
		}
	}
	ctr := o.Scope.Container(n.Name)
	vol := o.Scope.Network() + "-" + n.Name + "-windows"
	create := n.Name + "/create"
	g.Add(engine.Step{ID: create, Node: n.Name, Deps: []string{diskStep, "namespace/network"}, Timeout: 10 * time.Minute,
		Run: func(ctx context.Context) error {
			if o.Keep {
				_, _ = docker.Run(ctx, "rm", "-f", "-v", ctr)
			}
			_, disk, _, _, err := windowsDisk(ctx, v, n)
			if err != nil {
				return err
			}
			if err := windows.Clone(ctx, disk, vol, docker.LabelUser+"="+o.Scope.User, docker.LabelNamespace+"="+o.Scope.Namespace); err != nil {
				return fmt.Errorf("copying the Windows disk: %w", err)
			}
			env, args := windows.RunArgs(v, vol, o.Memory)
			sp := node.Spec{Scope: o.Scope, Name: n.Name, Image: windows.Image, Provider: n.Provider, OS: n.OS,
				CPUs: o.CPUs, Env: env, Args: args}
			return node.Create(ctx, sp)
		}})
	g.Add(engine.Step{ID: recipes.BootStep(n.Name), Node: n.Name, Deps: []string{create}, Timeout: 11 * time.Minute,
		Run: func(ctx context.Context) error { return windows.WaitSSH(ctx, ctr, 10*time.Minute) }})
	for _, c := range n.Components {
		if r, _ := recipes.LookupWindows(c.Keyword); r.Steps != nil {
			r.Steps(g, x, n, c)
		}
	}
	return nil
}

func releaseVersion(c *plan.Component) string {
	if c.Release != nil {
		return c.Release.Version
	}
	return ""
}

// windowsPreflight checks that EDB publishes the Windows installer of
// each PostgreSQL version asked for.
func windowsPreflight(ctx context.Context, p *plan.Plan) []string {
	var bad []string
	for _, n := range p.Nodes {
		if n.Provider != plan.ProviderWindows {
			continue
		}
		for _, c := range n.Components {
			r, ok := recipes.LookupWindows(c.Keyword)
			if !ok || r.Disk == nil {
				continue
			}
			if _, _, err := r.Disk(ctx, c); err != nil {
				bad = append(bad, n.Name+": "+err.Error())
			}
		}
	}
	return bad
}

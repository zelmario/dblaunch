// Package deploy turns a plan into a graph of steps and runs it: build or
// reuse node images, create the containers in parallel, wait for systemd,
// then configure and wire every component.
package deploy

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
)

// Options of a deploy.
type Options struct {
	Scope    docker.Scope
	Keep     bool
	Memory   string
	CPUs     string
	Parallel int // concurrent steps, 0 for no limit
	// Existing names nodes of the plan that are already deployed (deploy
	// --keep): they are not created or configured again, but other nodes
	// can depend on them.
	Existing []string
	// Reconfigure runs the configuration steps again on the nodes that
	// exist (playbook): no image builds, no new containers. Image and k8s
	// nodes count as existing. A failed step does not stop the others; it
	// is listed in Result.Tolerated, and verify judges the namespace.
	Reconfigure bool
	Events      func(engine.Event)
	// DefaultTag returns the image tag of an unpinned keyword (--fast).
	DefaultTag func(keyword string) string
}

// Result of a deploy.
type Result struct {
	Namespace string          `json:"namespace"`
	Duration  time.Duration   `json:"duration_ns"`
	Steps     []engine.Result `json:"steps"`
	// Tolerated are the steps that failed during a reconfigure and were let
	// through: wiring that was already in place often refuses to run twice.
	Tolerated []engine.Result `json:"tolerated,omitempty"`
}

// Build returns the step graph of a plan without running it.
func Build(p *plan.Plan, o Options) (*engine.Graph, error) {
	g := engine.NewGraph()
	x := &recipes.Ctx{Plan: p, Scope: o.Scope}
	recipes.UsePlan(p)
	var prep []string
	if !o.Reconfigure {
		// Before anything is removed: a version that does not exist must
		// not cost the environment that was there.
		g.Add(engine.Step{ID: "namespace/preflight", Timeout: time.Minute,
			Run: func(ctx context.Context) error { return Preflight(ctx, p, o.DefaultTag) }})
		prep = []string{"namespace/preflight"}
	}
	if !o.Keep && !o.Reconfigure {
		g.Add(engine.Step{ID: "namespace/clean", Deps: prep, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error { return docker.Destroy(ctx, o.Scope) }})
		prep = []string{"namespace/clean"}
	}
	g.Add(engine.Step{ID: "namespace/network", Deps: prep, Timeout: time.Minute,
		Run: func(ctx context.Context) error { return node.EnsureNetwork(ctx, o.Scope) }})

	// users lists, per base or stage image step, the node images built on
	// it. When all of them are here or prebuilt, the step has nothing to do.
	users := map[string][]string{}
	existing := map[string]bool{}
	for _, name := range o.Existing {
		existing[name] = true
	}
	// stubbed are the nodes whose steps are not run here, only stood in
	// for: they are already deployed.
	stubbed := map[string]bool{}
	for _, n := range p.Nodes {
		if existing[n.Name] || (o.Reconfigure && n.Provider != plan.ProviderOS) {
			stubbed[n.Name] = true
			// Steps other nodes may depend on, already done.
			done := func(context.Context) error { return nil }
			g.Add(engine.Step{ID: recipes.BootStep(n.Name), Node: n.Name, Run: done})
			for _, c := range n.Components {
				for _, phase := range []string{"configure", "initiate"} {
					// A k8s node may run one keyword twice (k8s-pg-standby).
					if id := recipes.StepID(n.Name, c.Keyword, phase); !g.Has(id) {
						g.Add(engine.Step{ID: id, Node: n.Name, Run: done})
					}
				}
			}
			continue
		}
		if n.Provider == plan.ProviderImage {
			if err := addImageNode(g, x, n, o); err != nil {
				return nil, err
			}
			continue
		}
		if n.Provider == plan.ProviderK8s {
			if err := addK8sNode(g, n, o); err != nil {
				return nil, err
			}
			continue
		}
		if n.Provider == plan.ProviderWindows {
			if err := addWindowsNode(g, x, n, o); err != nil {
				return nil, err
			}
			continue
		}
		if n.Provider != plan.ProviderOS {
			return nil, fmt.Errorf("%s: %s nodes are not supported by this build yet", n.Name, n.Provider)
		}
		n := n
		if o.Reconfigure {
			g.Add(engine.Step{ID: recipes.BootStep(n.Name), Node: n.Name, Deps: []string{"namespace/network"},
				Run: func(ctx context.Context) error {
					return node.WaitBoot(ctx, o.Scope.Container(n.Name), 2*time.Minute)
				}})
			for _, c := range n.Components {
				if r, _ := recipes.Lookup(c.Keyword); r.Steps != nil {
					r.Steps(g, x, n, c)
				}
			}
			continue
		}
		osd, ok := images.LookupOS(n.OS)
		if !ok {
			return nil, fmt.Errorf("%s: no base image for OS %q", n.Name, n.OS)
		}
		baseDF := images.BaseDockerfile(osd)
		baseTag := images.Tag("base", osd.Name, baseDF)
		baseStep := "image/" + baseTag
		if !g.Has(baseStep) {
			g.Add(engine.Step{ID: baseStep, Timeout: 30 * time.Minute,
				Run: func(ctx context.Context) error {
					if allHave(ctx, users[baseStep]) {
						return nil // every node image using it is here or prebuilt
					}
					return images.Build(ctx, baseTag, baseDF, nil)
				}})
		}
		var installs []images.Install
		for _, c := range n.Components {
			r, ok := recipes.Lookup(c.Keyword)
			if !ok {
				if recipes.HasFast(c.Keyword) {
					v := c.Spec
					if v == "" {
						v = "latest"
					}
					return nil, fmt.Errorf("%s: %s has no OS packages to install, it runs from its image: add ,docker-image (%s:%s,docker-image)", n.Name, c.Keyword, c.Keyword, v)
				}
				return nil, fmt.Errorf("%s: %s is not supported by this build yet", n.Name, c.Keyword)
			}
			if r.Image == nil {
				continue
			}
			in, err := r.Image(n, c, osd)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", n.Name, err)
			}
			installs = append(installs, in)
		}
		tag, imgStep := baseTag, baseStep
		if len(installs) == 0 {
			users[baseStep] = append(users[baseStep], "") // the node runs the base itself
		}
		// One image per component, each on top of the previous one: the
		// first is the image of the database alone, which is prebuilt for
		// common versions, so a node that adds pmm-client or pbm downloads
		// it and installs only the small rest.
		chain := []string{baseStep}
		present := map[string]bool{}
		for _, in := range installs {
			parent, parentStep := tag, imgStep
			df := images.LayerDockerfile(osd, parent, []images.Install{in}, present)
			t := images.Tag("node", osd.Name, df)
			step := "image/" + t
			deps := []string{parentStep}
			for _, st := range in.Stages {
				id := "image/" + st.Tag
				deps = append(deps, id)
				chain = append(chain, id) // needed only if the node image is not here
				if !g.Has(id) {
					st := st
					g.Add(engine.Step{ID: id, Timeout: 60 * time.Minute,
						Run: func(ctx context.Context) error {
							if allHave(ctx, users[id]) {
								return nil
							}
							return images.Build(ctx, st.Tag, st.Dockerfile, nil)
						}})
				}
			}
			if !g.Has(step) {
				g.Add(engine.Step{ID: step, Deps: deps, Timeout: 30 * time.Minute,
					Run: func(ctx context.Context) error {
						if allHave(ctx, users[step]) {
							return nil // every image built on it is here or prebuilt
						}
						return images.Build(ctx, t, df, nil)
					}})
			}
			chain = append(chain, step)
			tag, imgStep = t, step
		}
		if len(installs) > 0 {
			for _, st := range chain {
				users[st] = append(users[st], tag)
			}
		}
		create := n.Name + "/create"
		g.Add(engine.Step{ID: create, Node: n.Name, Deps: []string{imgStep, "namespace/network"}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error {
				if o.Keep {
					// A node named again with --keep is deployed afresh.
					_, _ = docker.Run(ctx, "rm", "-f", "-v", o.Scope.Container(n.Name))
				}
				sp := node.Spec{Scope: o.Scope, Name: n.Name, Image: tag, Provider: n.Provider, OS: n.OS,
					Memory: o.Memory, CPUs: o.CPUs, Systemd: true, Args: append(recipes.NodeArgs(x, n), exposeArgs(n.Expose)...)}
				return node.Create(ctx, sp)
			}})
		g.Add(engine.Step{ID: recipes.BootStep(n.Name), Node: n.Name, Deps: []string{create},
			Run: func(ctx context.Context) error {
				return node.WaitBoot(ctx, o.Scope.Container(n.Name), 2*time.Minute)
			}})
		for _, c := range n.Components {
			r, _ := recipes.Lookup(c.Keyword)
			if r.Steps != nil {
				r.Steps(g, x, n, c)
			}
		}
	}
	addStubs(g, stubbed)
	return g, g.Validate()
}

// addStubs adds a step that does nothing for every dependency on a step of
// a stubbed node that is missing: which steps a node had (join, an LDAP
// restart, mongos) depends on its components, and other nodes may wait
// for any of them. A missing step of a node deployed here is still an
// error.
func addStubs(g *engine.Graph, stubbed map[string]bool) {
	var missing []string
	seen := map[string]bool{}
	g.Each(func(st *engine.Step) {
		for _, d := range st.Deps {
			if g.Has(d) || seen[d] {
				continue
			}
			if name, _, ok := strings.Cut(d, "/"); ok && stubbed[name] {
				seen[d] = true
				missing = append(missing, d)
			}
		}
	})
	for _, d := range missing {
		name, _, _ := strings.Cut(d, "/")
		g.Add(engine.Step{ID: d, Node: name, Run: func(context.Context) error { return nil }})
	}
}

// Run deploys a plan.
// BuildError is a deploy that cannot start: the topology asks for a
// combination the recipes refuse. Nothing was created.
type BuildError struct{ Err error }

func (e *BuildError) Error() string { return e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

func Run(ctx context.Context, p *plan.Plan, o Options) (*Result, error) {
	g, err := Build(p, o)
	if err != nil {
		return nil, &BuildError{err}
	}
	var (
		mu        sync.Mutex
		tolerated []engine.Result
	)
	if o.Reconfigure {
		g.Each(func(st *engine.Step) {
			run, id, nodeName := st.Run, st.ID, st.Node
			st.Run = func(ctx context.Context) error {
				t := time.Now()
				if err := run(ctx); err != nil {
					mu.Lock()
					tolerated = append(tolerated, engine.Result{Step: id, Node: nodeName, Status: engine.Failed,
						Duration: time.Since(t), Error: err.Error()})
					mu.Unlock()
				}
				return nil
			}
		})
	}
	t0 := time.Now()
	steps, err := g.Run(ctx, o.Parallel, o.Events)
	return &Result{Namespace: p.Namespace, Duration: time.Since(t0), Steps: steps, Tolerated: tolerated}, err
}

// Summary returns the slowest steps, for timing reports.
func Summary(r *Result, n int) string {
	s := append([]engine.Result(nil), r.Steps...)
	sort.Slice(s, func(i, j int) bool { return s[i].Duration > s[j].Duration })
	if len(s) > n {
		s = s[:n]
	}
	var b strings.Builder
	for _, st := range s {
		fmt.Fprintf(&b, "  %-40s %6.1fs %s\n", st.Step, st.Duration.Seconds(), st.Status)
	}
	return b.String()
}

// addImageNode adds the steps of a node that runs a vendor image.
func addImageNode(g *engine.Graph, x *recipes.Ctx, n *plan.Node, o Options) error {
	// The database image, whatever order the node lists its components
	// in: companions such as pmm-client run beside it.
	comp, fr, ok := recipes.MainFast(n)
	if !ok {
		kw := ""
		if len(n.Components) > 0 {
			kw = n.Components[0].Keyword
		}
		return fmt.Errorf("%s: %s from an image is not supported by this build yet", n.Name, kw)
	}
	def := ""
	if o.DefaultTag != nil {
		def = o.DefaultTag(comp.Keyword)
	}
	ref := recipes.ImageRef(fr, comp, def)
	pull := "image/" + ref
	if !g.Has(pull) {
		g.Add(engine.Step{ID: pull, Timeout: 30 * time.Minute, Run: func(ctx context.Context) error {
			if images.Exists(ctx, ref) {
				return nil
			}
			_, err := docker.Run(ctx, "pull", "-q", ref)
			return err
		}})
	}
	runRef, imgStep := ref, pull
	if fr.Prepare != nil {
		prep := fr.Prepare(comp)
		tag := preparedTag(comp.Keyword, ref, prep)
		imgStep = "image/" + tag
		runRef = tag
		if !g.Has(imgStep) {
			g.Add(engine.Step{ID: imgStep, Deps: []string{pull}, Timeout: 15 * time.Minute,
				Run: func(ctx context.Context) error { return prepareImage(ctx, ref, tag, prep) }})
		}
	}
	deps := []string{imgStep, "namespace/network"}
	if fr.StartAfter != nil {
		deps = append(deps, fr.StartAfter(x, n, comp)...)
	}
	create := n.Name + "/create"
	g.Add(engine.Step{ID: create, Node: n.Name, Deps: deps, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			if o.Keep {
				_, _ = docker.Run(ctx, "rm", "-f", "-v", o.Scope.Container(n.Name))
			}
			env, args, cmd := fr.Run(x, n, comp)
			sp := node.Spec{Scope: o.Scope, Name: n.Name, Image: runRef, Provider: n.Provider,
				Memory: o.Memory, CPUs: o.CPUs, Env: env, Args: args, Cmd: cmd}
			if err := applyImageOptions(&sp, comp); err != nil {
				return err
			}
			return node.Create(ctx, sp)
		}})
	g.Add(engine.Step{ID: recipes.BootStep(n.Name), Node: n.Name, Deps: []string{create},
		Run: func(context.Context) error { return nil }})
	if fr.Steps != nil {
		fr.Steps(g, x, n, comp)
	}
	return nil
}

// allHave reports whether every image in tags is present or was pulled. An
// empty tag stands for a node that runs the base image itself.
func allHave(ctx context.Context, tags []string) bool {
	if len(tags) == 0 {
		return false
	}
	for _, t := range tags {
		if t == "" || !images.Have(ctx, t) {
			return false
		}
	}
	return true
}

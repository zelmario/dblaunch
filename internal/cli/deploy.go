package cli

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/zelmario/dblaunch/internal/corpus"
	"sort"
	"sync"
	"time"

	"fmt"
	"github.com/zelmario/dblaunch/internal/deploy"
	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/state"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// buildPlan validates deploy arguments and resolves every version.
func buildPlan(g *globals, args []string, keep, fast bool) (*plan.Plan, error) {
	switch g.provider {
	case "", "docker":
	case "docker-image":
		fast = true
	case "kubectl":
		// -p kubectl is provider:kubectl on every node: the operators go
		// to the current kube context instead of a new k3d cluster.
		withProvider := []string{"provider:kubectl"}
		for _, a := range args {
			withProvider = append(withProvider, a)
			if _, isNode := dsl.NodeIndex(a); isNode {
				withProvider = append(withProvider, "provider:kubectl")
			}
		}
		args = withProvider
	default:
		return nil, &ExitError{Code: plan.CodeUnknownOption,
			Err: fmt.Errorf("Error: unknown provider %q: use docker, docker-image or kubectl", g.provider)}
	}
	o := plan.Options{Namespace: g.scope().Namespace, Fast: fast, Arch: g.arch(), Keep: keep}
	cat, err := loadCatalog()
	if err != nil {
		return nil, err
	}
	o.Catalog = cat
	p, errs := plan.Build(args, o)
	if errs != nil {
		if g.json {
			_ = g.printJSON(map[string]any{"ok": false, "code": errs.ExitCode(), "problems": errs.Problems})
			return nil, &ExitError{Code: errs.ExitCode(), Err: fmt.Errorf("")}
		}
		return nil, &ExitError{Code: errs.ExitCode(), Err: errs}
	}
	if fast && !g.json {
		var osNodes []string
		for _, n := range p.Nodes {
			if n.Provider == plan.ProviderOS {
				osNodes = append(osNodes, n.Name)
			}
		}
		if len(osNodes) > 0 {
			verb := "runs"
			if len(osNodes) > 1 {
				verb = "run"
			}
			fmt.Fprintf(g.stderr, "Note: %s %s on a full OS: a keyword there has no image.\n", strings.Join(osNodes, ", "), verb)
		}
	}
	return p, nil
}

func deployCmd(g *globals) *cobra.Command {
	var keep, fast bool
	c := &cobra.Command{
		Use:   "deploy [node0 keywords] [nodeN keywords]...",
		Short: "Deploy an environment (run 'deploy help' for the syntax)",
		Long: `Deploy nodes and wire them together. Without --keep, the namespace is
destroyed first. Examples:

  dblaunch deploy ps:8.4 node1 ps:8.4,master=node0
  dblaunch deploy os:el9 psmdb:8.0,replica-set=rs0 node1 os:el9 psmdb:8.0,replica-set=rs0,master=node0
  dblaunch deploy --fast pg:17 node1 pg:17,master=node0

Run 'dblaunch deploy help keywords' for every keyword, and
'dblaunch deploy help <keyword>' for its options.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == "help" {
				return deployHelp(g, args[1:])
			}
			p, err := buildPlan(g, args, keep, fast)
			if err != nil {
				return err
			}
			return runDeploy(g, p, keep)
		},
	}
	c.Flags().BoolVar(&keep, "keep", false, "keep the existing namespace and add or update nodes")
	c.Flags().BoolVar(&fast, "fast", false, "deploy from vendor images, no OS install (nodes with a keyword that has no image run a full OS)")
	return c
}

func planCmd(g *globals) *cobra.Command {
	var keep, fast bool
	c := &cobra.Command{
		Use:   "plan [deploy arguments]",
		Short: "Show what a deploy would create, without creating anything",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := buildPlan(g, args, keep, fast)
			if err != nil {
				return err
			}
			for _, n := range p.Nodes {
				n.Image = deploy.NodeImage(n, defaultTag)
			}
			// The deploy's own step graph: a topology deploy would refuse
			// (a KDC on el8, a standby without storage...) fails here too.
			if _, err := deploy.Build(p, deploy.Options{Scope: g.scope(), Keep: keep, DefaultTag: defaultTag}); err != nil {
				if g.json {
					_ = g.printJSON(map[string]any{"ok": false, "code": plan.CodeUnknownOption, "error": err.Error()})
					return &ExitError{Code: plan.CodeUnknownOption, Err: fmt.Errorf("")}
				}
				return &ExitError{Code: plan.CodeUnknownOption, Err: fmt.Errorf("Error: %v", err)}
			}
			if err := deploy.Preflight(cmd.Context(), p, defaultTag); err != nil {
				if g.json {
					_ = g.printJSON(map[string]any{"problems": []map[string]any{{"code": plan.CodeUnknownVersion, "message": err.Error()}}})
					return &ExitError{Code: plan.CodeUnknownVersion, Err: fmt.Errorf("")}
				}
				return &ExitError{Code: plan.CodeUnknownVersion, Err: err}
			}
			if g.json {
				return g.printJSON(p)
			}
			printPlan(g, p)
			return nil
		},
	}
	c.Flags().BoolVar(&keep, "keep", false, "plan against the existing namespace")
	c.Flags().BoolVar(&fast, "fast", false, "plan vendor-image nodes (nodes with a keyword that has no image run a full OS)")
	return c
}

func printPlan(g *globals, p *plan.Plan) {
	w := g.stdout
	fmt.Fprintf(w, "namespace %s\n", p.Namespace)
	for _, n := range p.Nodes {
		where := n.Provider
		if n.OS != "" {
			where += " " + n.OS
		}
		if n.Image != "" {
			where += " " + n.Image
		}
		fmt.Fprintf(w, "%s (%s)\n", n.Name, where)
		for _, c := range n.Components {
			ver := c.Spec
			if c.Release != nil {
				ver = c.Release.Version
			}
			if ver == "" {
				ver = "default"
			}
			line := "  " + c.Keyword + " " + ver
			if len(c.Nodes) > 0 {
				line += " nodes=" + strings.Join(c.Nodes, ",")
			}
			for _, r := range c.Refs {
				if r.Option != c.Keyword {
					line += " " + r.Option + "->" + r.Node
				}
			}
			fmt.Fprintln(w, line)
		}
	}
}

const deployHelpBanner = `Help on deployment commands:
dblaunch deploy help              # shows a full list of examples
dblaunch deploy help [keyword]    # shows options and examples for a keyword (software)
dblaunch deploy help keywords     # shows a list of keywords (software)
`

// deployHelp prints the examples, the keyword list, or a keyword's
// options and examples. Every example is a deploy that verify proved
// (internal/corpus).
func deployHelp(g *globals, args []string) error {
	w := g.stdout
	examples := corpus.Examples()
	sort.Slice(examples, func(i, j int) bool { return examples[i].Command() < examples[j].Command() })
	if len(args) == 0 {
		if g.json {
			return g.printJSON(examples)
		}
		fmt.Fprint(w, deployHelpBanner)
		fmt.Fprint(w, `
Syntax: dblaunch deploy [node0 keywords] node1 [keywords] node2 [keywords]...
Each keyword is written keyword[:version][,option=value][,flag]. Options that
name another node (master=node0, s3=node0/bucket, server=node0:8443) wire the
nodes together. 'dblaunch plan <deploy arguments>' shows what a deploy creates.

Examples:
`)
		for _, e := range examples {
			fmt.Fprintln(w, "dblaunch deploy "+e.Command())
		}
		return nil
	}
	if args[0] == "keywords" {
		if g.json {
			return g.printJSON(keywords.All())
		}
		for _, k := range keywords.All() {
			line := k.Name
			if len(k.Aliases) > 0 {
				line += " (" + strings.Join(k.Aliases, ", ") + ")"
			}
			fmt.Fprintln(w, line)
		}
		return nil
	}
	type keywordHelp struct {
		*keywords.Keyword
		Examples []string `json:"examples"`
	}
	var out []keywordHelp
	for _, a := range args {
		k, ok := keywords.Lookup(a)
		if !ok {
			return exitf(plan.CodeUnknownKeyword, "unknown keyword %q, run 'dblaunch deploy help keywords'", a)
		}
		h := keywordHelp{Keyword: k}
		for _, e := range examples {
			if usesKeyword(e.Args, k.Name) {
				h.Examples = append(h.Examples, "dblaunch deploy "+e.Command())
			}
		}
		out = append(out, h)
	}
	if g.json {
		if len(out) == 1 {
			return g.printJSON(out[0])
		}
		return g.printJSON(out)
	}
	for i, h := range out {
		if i > 0 {
			fmt.Fprintln(w)
		}
		k := h.Keyword
		fmt.Fprintf(w, "%s", k.Name)
		if len(k.Aliases) > 0 {
			fmt.Fprintf(w, " (aliases: %s)", strings.Join(k.Aliases, ", "))
		}
		fmt.Fprintln(w)
		printOpts := func(title string, opts []keywords.Option) {
			if len(opts) == 0 {
				return
			}
			fmt.Fprintln(w, title)
			for _, o := range opts {
				line := "  " + o.Name
				if o.Default != "" {
					line += " (default " + o.Default + ")"
				}
				fmt.Fprintln(w, line)
			}
		}
		printOpts("options:", k.Options)
		if k.Image {
			printOpts("options with docker-image or --fast:", k.ImageOptions)
		}
		if len(h.Examples) > 0 {
			fmt.Fprintln(w, "examples:")
			for _, e := range h.Examples {
				fmt.Fprintln(w, "  "+e)
			}
		}
	}
	return nil
}

// usesKeyword reports whether deploy arguments use keyword kw (by its
// name or an alias) on some node.
func usesKeyword(args []string, kw string) bool {
	for _, t := range args {
		name := t
		if i := strings.IndexAny(name, ":,"); i >= 0 {
			name = name[:i]
		}
		if k, ok := keywords.Lookup(name); ok && k.Name == kw {
			return true
		}
	}
	return false
}

func runDeploy(g *globals, p *plan.Plan, keep bool) error {
	if err := docker.Usable(context.Background()); err != nil {
		return &ExitError{Code: plan.CodeNotConfigured, Err: fmt.Errorf("Error: %v", err)}
	}
	var mu sync.Mutex
	var prog *progress
	if !g.json {
		prog = newProgress(g.stdout, g.verbose)
	}
	events := func(e engine.Event) {
		if prog != nil {
			prog.Event(e)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(g.stdout).Encode(e)
	}
	full, existing := p, []string(nil)
	if keep {
		if old, lerr := state.Load(dataDir(), g.scope()); lerr == nil {
			full, existing = state.Merge(old.Plan, p)
		}
	}
	res, err := deploy.Run(context.Background(), full, deploy.Options{
		Scope: g.scope(), Keep: keep, Memory: g.memory, CPUs: g.cpus, Events: events, Existing: existing,
		DefaultTag: defaultTag,
	})
	if prog != nil {
		prog.Close()
	}
	created, cleaned, preflightFailed := keep, false, false
	if res != nil {
		for _, r := range res.Steps {
			ran := r.Status == engine.Succeeded || r.Status == engine.Failed
			switch {
			case r.Step == "namespace/clean" && r.Status == engine.Succeeded:
				cleaned = true
			case r.Step == "namespace/preflight" && r.Status == engine.Failed:
				preflightFailed = true
			case ran && strings.HasPrefix(r.Step, "node"):
				// A node step ran: an OS or image container, or an
				// operator on a cluster that already existed.
				created = true
			}
		}
		if !created && cleaned {
			// The old environment is gone and nothing new exists: a
			// record would make info show nodes that never existed. When
			// the deploy stopped before the clean (a version that does
			// not exist), the old environment and its record stay.
			_ = state.Remove(dataDir(), g.scope())
		}
	}
	if res != nil && created {
		cmd := commandLine()
		if serr := state.Save(dataDir(), g.scope(), &state.Namespace{User: g.scope().User, Namespace: g.scope().Namespace,
			Deployed: time.Now().UTC(), Command: cmd, Plan: full}); serr != nil {
			fmt.Fprintln(g.stderr, "Warning: could not record the namespace:", serr)
		}
	}
	if res == nil {
		var be *deploy.BuildError
		if errors.As(err, &be) {
			// An unsupported combination, found before anything ran.
			return exitf(plan.CodeUnknownOption, "Error: %v", err)
		}
		return exitf(plan.CodeError, "Error: %v", err)
	}
	code := plan.CodeDeployFailed
	if preflightFailed {
		code = plan.CodeUnknownVersion // as plan answers for the same command
	}
	if g.json {
		_ = g.printJSON(map[string]any{"ok": err == nil, "namespace": res.Namespace,
			"duration_ns": res.Duration, "error": errString(err), "code": map[bool]int{true: 0, false: code}[err == nil]})
		if err != nil {
			// The result above is the error report: one JSON document.
			return &ExitError{Code: code, Err: fmt.Errorf("")}
		}
	} else if err == nil {
		fmt.Fprintf(g.stdout, "Deployed namespace %s in %.1fs.\n", res.Namespace, res.Duration.Seconds())
		if ns, lerr := state.Load(dataDir(), g.scope()); lerr == nil {
			printSummary(g.stdout, buildSummary(context.Background(), g.scope(), ns))
			fmt.Fprintln(g.stdout, "\nShow this again with: "+dblaunchCmd(g.scope().Namespace)+" info")
		}
	}
	if err != nil {
		return exitf(code, "Error: deploy failed: %v", err)
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// defaultTag is the image tag of an unpinned keyword with --fast: the
// series an unpinned OS deploy would choose, else "latest".
func defaultTag(keyword string) string {
	cat, err := loadCatalog()
	if err != nil {
		return ""
	}
	r, err := cat.Resolve(keyword, "", "el9", "x86_64")
	if err != nil {
		return ""
	}
	return r.Series
}

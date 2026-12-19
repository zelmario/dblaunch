package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/corpus"
	"github.com/zelmario/dblaunch/internal/deploy"
	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/state"
)

// testResult is one built-in test run.
type testResult struct {
	Name    string  `json:"name"`
	Command string  `json:"command"`
	Status  string  `json:"status"` // PASSED, FAILED, SKIPPED
	Deploy  float64 `json:"deploy_seconds,omitempty"`
	Verify  float64 `json:"verify_seconds,omitempty"`
	Checks  string  `json:"checks,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	Log     string  `json:"log,omitempty"`
}

var checksPassed = regexp.MustCompile(`All \d+ checks passed`)

func testCmd(g *globals) *cobra.Command {
	var skipOS, registryCache string
	c := &cobra.Command{
		Use:   "test <name|all|list>",
		Short: "Run the built-in deploy tests",
		Long: `Run dbLaunch's built-in deploy tests (internal/corpus/corpus.txt). Each
test destroys the namespace, deploys, runs verify and destroys again, in
the namespace given with -n. 'list' prints the tests, 'all' runs every
test, and any other argument selects the tests whose name contains it, or
matches it as a LIKE pattern when it has % or _. Exit code 4 when a test
fails.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sel := corpus.Select(corpus.All(), args[0])
			var skip []string
			if skipOS != "" {
				skip = strings.Split(skipOS, ",")
			}
			if args[0] == "list" {
				return listTests(g, sel, skip, registryCache)
			}
			if len(sel) == 0 {
				return exitf(plan.CodeError, "Error: no built-in test matches %q, run 'dblaunch test list'", args[0])
			}
			return runTests(g, sel, skip, registryCache)
		},
	}
	c.Flags().StringVar(&skipOS, "skip-os", "", "skip tests for these OSes, comma separated (el7,jammy)")
	c.Flags().StringVar(&registryCache, "registry-cache", "", "add this registry mirror to every k3d test")
	return c
}

func listTests(g *globals, sel []corpus.Entry, skip []string, cache string) error {
	type row struct {
		Name    string `json:"name"`
		Command string `json:"command"`
		Skipped bool   `json:"skipped,omitempty"`
	}
	var rows []row
	for _, e := range sel {
		_, sk := corpus.SkipOS(e, skip)
		rows = append(rows, row{e.Name, strings.Join(corpus.WithRegistryCache(e.Args, cache), " "), sk})
	}
	if g.json {
		if rows == nil {
			rows = []row{}
		}
		return g.printJSON(rows)
	}
	for _, r := range rows {
		mark := ""
		if r.Skipped {
			mark = "  (skipped by --skip-os)"
		}
		fmt.Fprintf(g.stdout, "%-20s dblaunch deploy %s%s\n", r.Name, r.Command, mark)
	}
	return nil
}

// sub runs a dblaunch command in process, with the namespace and node
// limits of this run, and returns its exit code and output.
func (g *globals) sub(args ...string) (int, string) {
	var argv []string
	if g.namespace != "" {
		argv = append(argv, "-n", g.namespace)
	}
	if g.memory != "" {
		argv = append(argv, "-m", g.memory)
	}
	if g.cpus != "" {
		argv = append(argv, "--cpus", g.cpus)
	}
	var out bytes.Buffer
	code := Main(append(argv, args...), &out, &out)
	return code, out.String()
}

func runTests(g *globals, sel []corpus.Entry, skip []string, cache string) error {
	logDir := filepath.Join(dataDir(), "test-results")
	var results []testResult
	failed := 0
	for _, e := range sel {
		args := corpus.WithRegistryCache(e.Args, cache)
		r := testResult{Name: e.Name, Command: strings.Join(args, " ")}
		if osName, sk := corpus.SkipOS(e, skip); sk {
			r.Status, r.Reason = "SKIPPED", "--skip-os "+osName
		} else {
			var log bytes.Buffer
			fmt.Fprintf(&log, "### dblaunch deploy %s\n", r.Command)
			_, out := g.sub("destroy")
			log.WriteString(out)
			t0 := time.Now()
			code, out := g.sub(append([]string{"deploy"}, args...)...)
			log.WriteString(out)
			r.Deploy = time.Since(t0).Seconds()
			if code != 0 {
				r.Status, r.Reason = "FAILED", fmt.Sprintf("deploy exit %d: %s", code, lastLine(out))
			} else {
				t1 := time.Now()
				code, out = g.sub("verify")
				log.WriteString("### dblaunch verify\n" + out)
				r.Verify = time.Since(t1).Seconds()
				if code != 0 {
					r.Status, r.Reason = "FAILED", "verify: "+lastLine(out)
				} else {
					r.Status, r.Checks = "PASSED", checksPassed.FindString(out)
				}
			}
			_, out = g.sub("destroy")
			log.WriteString(out)
			if r.Status == "FAILED" {
				failed++
				if err := os.MkdirAll(logDir, 0o755); err == nil {
					r.Log = filepath.Join(logDir, e.Name+".log")
					_ = os.WriteFile(r.Log, log.Bytes(), 0o644)
				}
			}
		}
		results = append(results, r)
		if !g.json {
			printTest(g, r)
		}
	}
	if g.json {
		_ = g.printJSON(results)
	}
	if failed > 0 {
		return exitf(plan.CodeDeployFailed, "Error: %d of %d tests failed", failed, len(results))
	}
	return nil
}

func printTest(g *globals, r testResult) {
	switch r.Status {
	case "PASSED":
		fmt.Fprintf(g.stdout, "PASSED   %-20s deploy %6.1fs  verify %5.1fs  %s\n", r.Name, r.Deploy, r.Verify, r.Checks)
	case "SKIPPED":
		fmt.Fprintf(g.stdout, "SKIPPED  %-20s %s\n", r.Name, r.Reason)
	default:
		fmt.Fprintf(g.stdout, "FAILED   %-20s deploy %6.1fs  %s\n         log: %s\n", r.Name, r.Deploy, r.Reason, r.Log)
	}
}

func playbookCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "playbook",
		Short: "Run the configuration of the namespace again",
		Long: `Run the configuration steps of every OS node of the namespace again, on
the containers that exist, from what was recorded at deploy time. Images
are not rebuilt and containers are not recreated. Image and Kubernetes
nodes are left as they are. A step that refuses to run twice (replication
already wired) does not stop the others; verify runs at the end and sets
the exit code.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s := g.scope()
			ns, err := state.Load(dataDir(), s)
			if errors.Is(err, state.ErrNone) {
				return exitf(plan.CodeError, "Error: nothing was deployed in namespace %s from this host", s.Namespace)
			}
			if err != nil {
				return err
			}
			osNodes := 0
			for _, n := range ns.Plan.Nodes {
				if n.Provider == plan.ProviderOS && len(n.Components) > 0 {
					osNodes++
				}
			}
			if osNodes == 0 {
				fmt.Fprintf(g.stdout, "No OS nodes with components in namespace %s, nothing to configure.\n", s.Namespace)
				return nil
			}
			t0 := time.Now()
			res, err := deploy.Run(context.Background(), ns.Plan, deploy.Options{
				Scope: s, Keep: true, Reconfigure: true, Events: stepPrinter(g, t0),
			})
			if res == nil {
				return exitf(plan.CodeError, "Error: %v", err)
			}
			if err != nil {
				return exitf(plan.CodeDeployFailed, "Error: playbook failed: %v", err)
			}
			// Wiring already in place may refuse to run twice: verify is
			// what tells whether the namespace works.
			checks := deploy.Verify(context.Background(), ns.Plan, s)
			var bad []deploy.CheckResult
			for _, c := range checks {
				if !c.OK {
					bad = append(bad, c)
				}
			}
			if g.json {
				_ = g.printJSON(map[string]any{"ok": len(bad) == 0, "namespace": s.Namespace,
					"duration_ns": res.Duration, "steps_not_rerun": res.Tolerated, "checks": checks})
			} else {
				for _, t := range res.Tolerated {
					fmt.Fprintf(g.stdout, "  %-40s not rerun: %s\n", t.Step, lastLine(t.Error))
				}
				for _, c := range bad {
					fmt.Fprintf(g.stdout, "  %s %s %s FAILED: %s\n", c.Node, c.Component, c.Check, lastLine(c.Error))
				}
			}
			if len(bad) > 0 {
				return exitf(plan.CodeDeployFailed, "Error: %d of %d checks failed after the playbook", len(bad), len(checks))
			}
			if !g.json {
				fmt.Fprintf(g.stdout, "Configured namespace %s again in %.1fs, all %d checks passed.\n",
					s.Namespace, res.Duration.Seconds(), len(checks))
			}
			return nil
		},
	}
}

// stepPrinter prints step events as deploy does.
func stepPrinter(g *globals, t0 time.Time) func(engine.Event) {
	var mu sync.Mutex
	return func(e engine.Event) {
		mu.Lock()
		defer mu.Unlock()
		if g.json {
			return
		}
		el := time.Since(t0).Seconds()
		switch e.Status {
		case engine.Succeeded:
			fmt.Fprintf(g.stdout, "%6.1fs  %-40s ok (%.1fs)\n", el, e.Step, e.Duration.Seconds())
		case engine.Failed:
			fmt.Fprintf(g.stdout, "%6.1fs  %-40s FAILED (%.1fs)\n", el, e.Step, e.Duration.Seconds())
		}
	}
}

func shellCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "shell [node]",
		Short: "Open a tools shell with kubectl and helm for the namespace",
		Long: `Open an interactive shell on this host with kubectl, helm and k3d on the
PATH. When the namespace has a k3d cluster (on the given node, else the
first one), KUBECONFIG points at it.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			if err := k8s.EnsureTools(ctx); err != nil {
				return exitf(plan.CodeBackend, "Error: tools: %v", err)
			}
			s := g.scope()
			kc := ""
			if ns, err := state.Load(dataDir(), s); err == nil {
				for _, n := range ns.Plan.Nodes {
					if n.Provider != plan.ProviderK8s || (len(args) == 1 && n.Name != args[0]) {
						continue
					}
					if p := k8s.KubeconfigPath(k8s.ClusterName(s, n.Name)); fileExists(p) {
						kc = p
						break
					}
				}
			}
			if len(args) == 1 && kc == "" {
				fmt.Fprintf(g.stderr, "No k3d cluster on %s in namespace %s: KUBECONFIG is left as it is.\n", args[0], s.Namespace)
			}
			sh := os.Getenv("SHELL")
			if sh == "" {
				sh = "/bin/bash"
			}
			env := append(os.Environ(), "PATH="+k8s.BinDir()+string(os.PathListSeparator)+os.Getenv("PATH"),
				"DBLAUNCH_NAMESPACE="+s.Namespace)
			if kc != "" {
				env = append(env, "KUBECONFIG="+kc)
				fmt.Fprintf(g.stderr, "KUBECONFIG=%s\n", kc)
			}
			if isTerminal() {
				fmt.Fprintf(g.stderr, "kubectl, helm and k3d are on the PATH. Type exit to leave.\n")
			}
			var shArgs []string
			if isTerminal() {
				shArgs = []string{"-i"}
			}
			c := exec.Command(sh, shArgs...)
			c.Env, c.Stdin, c.Stdout, c.Stderr = env, os.Stdin, os.Stdout, os.Stderr
			if err := c.Run(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					return &ExitError{Code: ee.ExitCode(), Err: fmt.Errorf("")}
				}
				return err
			}
			return nil
		},
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// parseNodeMap reads anydbver's node0=value,node1=value lists. A bare value
// applies to node0.
func parseNodeMap(s string) (map[string]string, error) {
	m := map[string]string{}
	if strings.TrimSpace(s) == "" {
		return m, nil
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			k, v = "node0", part
		}
		if k == "default" {
			k = "node0"
		}
		if _, ok := dsl.NodeIndex(k); !ok {
			return nil, fmt.Errorf("%q is not a node name", k)
		}
		m[k] = v
	}
	return m, nil
}

// bareNode is one OS node without components.
type bareNode struct {
	Name, OS, Expose string
	Privileged       bool
}

// createBareNodes creates the network and OS nodes with only the base
// image, waits until systemd runs on each, and records them in the
// namespace state next to what is already there.
func createBareNodes(g *globals, nodes []bareNode) error {
	ctx := context.Background()
	s := g.scope()
	if err := node.EnsureNetwork(ctx, s); err != nil {
		return err
	}
	var mu sync.Mutex
	var errs []string
	var wg sync.WaitGroup
	built := map[string]*sync.Once{}
	for _, n := range nodes {
		if _, ok := built[n.OS]; !ok {
			built[n.OS] = &sync.Once{}
		}
	}
	buildErr := map[string]error{}
	for _, n := range nodes {
		wg.Add(1)
		go func(n bareNode) {
			defer wg.Done()
			fail := func(err error) {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("%s: %v", n.Name, err))
				mu.Unlock()
			}
			osd, ok := images.LookupOS(n.OS)
			if !ok {
				fail(fmt.Errorf("unknown OS %q (one of %s)", n.OS, strings.Join(images.OSNames(), ", ")))
				return
			}
			df := images.BaseDockerfile(osd)
			tag := images.Tag("base", osd.Name, df)
			built[n.OS].Do(func() {
				if !images.Exists(ctx, tag) {
					err := images.Build(ctx, tag, df, nil)
					mu.Lock()
					buildErr[n.OS] = err
					mu.Unlock()
				}
			})
			mu.Lock()
			berr := buildErr[n.OS]
			mu.Unlock()
			if berr != nil {
				fail(berr)
				return
			}
			_, _ = docker.Run(ctx, "rm", "-f", "-v", s.Container(n.Name))
			sp := node.Spec{Scope: s, Name: n.Name, Image: tag, Provider: plan.ProviderOS, OS: osd.Name,
				Memory: g.memory, CPUs: g.cpus, Systemd: true, Unprivileged: !n.Privileged}
			if n.Expose != "" {
				sp.Args = []string{"-p", n.Expose}
			}
			if err := node.Create(ctx, sp); err != nil {
				fail(err)
				return
			}
			if err := node.WaitBoot(ctx, s.Container(n.Name), 2*time.Minute); err != nil {
				fail(err)
			}
		}(n)
	}
	wg.Wait()
	// Record what exists, even after a partial failure.
	p := &plan.Plan{Namespace: s.Namespace}
	if old, err := state.Load(dataDir(), s); err == nil && old.Plan != nil {
		p = old.Plan
	}
	for _, n := range nodes {
		idx, _ := dsl.NodeIndex(n.Name)
		nn := &plan.Node{Name: n.Name, Index: idx, OS: n.OS, Provider: plan.ProviderOS, Components: []*plan.Component{}}
		if n.Expose != "" {
			nn.Expose = []string{n.Expose}
		}
		replaced := false
		for i, x := range p.Nodes {
			if x.Name == n.Name {
				p.Nodes[i], replaced = nn, true
			}
		}
		if !replaced {
			p.Nodes = append(p.Nodes, nn)
		}
	}
	sort.SliceStable(p.Nodes, func(i, j int) bool { return p.Nodes[i].Index < p.Nodes[j].Index })
	cmdline := append([]string{"dblaunch"}, os.Args[1:]...)
	if err := state.Save(dataDir(), s, &state.Namespace{User: s.User, Namespace: s.Namespace,
		Deployed: time.Now().UTC(), Command: cmdline, Plan: p}); err != nil {
		fmt.Fprintln(g.stderr, "Warning: could not record the namespace:", err)
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return exitf(plan.CodeDeployFailed, "Error: %s", strings.Join(errs, "; "))
	}
	if g.json {
		return g.printJSON(map[string]any{"ok": true, "namespace": s.Namespace, "nodes": nodes})
	}
	for _, n := range nodes {
		fmt.Fprintf(g.stdout, "%s (%s) is running: dblaunch -n %s exec %s\n", n.Name, n.OS, s.Namespace, n.Name)
	}
	return nil
}

func namespaceCreateCmd(g *globals) *cobra.Command {
	var osList, privList string
	c := &cobra.Command{
		Use:   "create <namespace>",
		Short: "Create a namespace with bare OS nodes",
		Long: `Create the namespace network and, for each node named in --os, an OS node
with systemd and no database. Without --os only the network is created.

  dblaunch namespace create ticket123 --os node0=el9,node1=jammy`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			g.namespace = args[0]
			oses, err := parseNodeMap(osList)
			if err != nil {
				return exitf(plan.CodeError, "Error: --os: %v", err)
			}
			privs, err := parseNodeMap(privList)
			if err != nil {
				return exitf(plan.CodeError, "Error: --privileged: %v", err)
			}
			if len(oses) == 0 {
				if err := node.EnsureNetwork(context.Background(), g.scope()); err != nil {
					return err
				}
				fmt.Fprintf(g.stdout, "Namespace %s created, without nodes.\n", args[0])
				return nil
			}
			var nodes []bareNode
			for name, o := range oses {
				nodes = append(nodes, bareNode{Name: name, OS: o, Privileged: privs[name] != "false"})
			}
			sort.Slice(nodes, func(i, j int) bool { return nodeIdx(nodes[i].Name) < nodeIdx(nodes[j].Name) })
			return createBareNodes(g, nodes)
		},
	}
	c.Flags().StringVarP(&osList, "os", "o", "", "OS of each node: node0=el9,node1=jammy")
	c.Flags().StringVar(&privList, "privileged", "", "privileged nodes: node0=true,node1=false (default true)")
	return c
}

func nodeIdx(name string) int { i, _ := dsl.NodeIndex(name); return i }

func containerCreateCmd(g *globals) *cobra.Command {
	var osName, expose string
	var privileged bool
	c := &cobra.Command{
		Use:   "create <node>",
		Short: "Create a bare OS node in the namespace",
		Long: `Create one OS node with systemd and no database in the namespace,
creating the namespace network when it does not exist yet.

  dblaunch container create node3 --os el9 --expose 8080:80`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, ok := dsl.NodeIndex(args[0]); !ok {
				return exitf(plan.CodeError, "Error: %q is not a node name (node0, node1...)", args[0])
			}
			if osName == "" {
				osName = keywords.DefaultOS
			}
			return createBareNodes(g, []bareNode{{Name: args[0], OS: osName, Expose: expose, Privileged: privileged}})
		},
	}
	c.Flags().StringVarP(&osName, "os", "o", "", "OS of the node (default el8)")
	c.Flags().StringVar(&expose, "expose", "", "publish a port, as docker -p (8080:80)")
	c.Flags().BoolVar(&privileged, "privileged", true, "run the node privileged")
	return c
}

// removeCaches removes dbLaunch's images, the registry mirror volumes of
// k3d clusters and the download caches in the data directory. Images a
// container still uses are kept.
func removeCaches(g *globals, dryRun bool, prefix string) error {
	ctx := context.Background()
	out, err := docker.Run(ctx, "images", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")
	if err != nil {
		return err
	}
	// Images a container (running or not) was created from stay.
	inUse := map[string]bool{}
	if ids, err := docker.Run(ctx, "ps", "-aq"); err == nil && strings.TrimSpace(ids) != "" {
		if used, err := docker.Run(ctx, append([]string{"inspect", "-f", "{{.Image}}"}, strings.Fields(ids)...)...); err == nil {
			for _, id := range strings.Fields(used) {
				inUse[id] = true
			}
		}
	}
	var imgs, kept []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		ref, id, _ := strings.Cut(strings.TrimSpace(l), " ")
		if !strings.HasPrefix(ref, prefix) || strings.HasSuffix(ref, ":<none>") {
			continue
		}
		if inUse[id] {
			kept = append(kept, ref)
		} else {
			imgs = append(imgs, ref)
		}
	}
	sort.Strings(imgs)
	sort.Strings(kept)
	var vols []string
	dirs := []string{}
	if prefix == "dblaunch/" {
		if vout, err := docker.Run(ctx, "volume", "ls", "-q", "--filter", "name=dblaunch-mirror-"); err == nil {
			vols = strings.Fields(vout)
		}
		for _, d := range []string{filepath.Join(k8s.DataDir(), "k8s", "cache"), filepath.Join(k8s.DataDir(), "helm", "cache")} {
			if fileExists(d) {
				dirs = append(dirs, d)
			}
		}
	}
	verb := "Removed"
	if dryRun {
		verb = "Would remove"
	}
	var removed []string
	for _, im := range imgs {
		if dryRun {
			removed = append(removed, im)
			continue
		}
		if _, err := docker.Run(ctx, "rmi", im); err != nil {
			kept = append(kept, im)
			continue
		}
		removed = append(removed, im)
	}
	for _, v := range vols {
		if dryRun {
			removed = append(removed, "volume "+v)
		} else if _, err := docker.Run(ctx, "volume", "rm", v); err == nil {
			removed = append(removed, "volume "+v)
		} else {
			kept = append(kept, "volume "+v)
		}
	}
	for _, d := range dirs {
		if !dryRun {
			_ = os.RemoveAll(d)
		}
		removed = append(removed, d)
	}
	if g.json {
		return g.printJSON(map[string]any{"dry_run": dryRun, "removed": nonNil(removed), "kept_in_use": nonNil(kept)})
	}
	for _, r := range removed {
		fmt.Fprintf(g.stdout, "%s %s\n", verb, r)
	}
	for _, k := range kept {
		fmt.Fprintf(g.stdout, "Kept %s: a container still uses it\n", k)
	}
	if len(removed)+len(kept) == 0 {
		fmt.Fprintln(g.stdout, "No dbLaunch cache to remove.")
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

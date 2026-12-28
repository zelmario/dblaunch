package cli

import (
	"context"
	"fmt"
	"github.com/zelmario/dblaunch/internal/windows"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/chaos"
	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/state"
)

func listContainers(g *globals, all bool) error {
	ns := g.scope().Namespace
	if all {
		ns = ""
	}
	listed, err := docker.List(context.Background(), g.user(), ns)
	if err != nil {
		return err
	}
	// chaos helpers share a node's network but are not nodes.
	var cs []docker.Container
	for _, c := range listed {
		if c.Provider != "chaos" {
			cs = append(cs, c)
		}
	}
	if g.json {
		if cs == nil {
			cs = []docker.Container{}
		}
		return g.printJSON(cs)
	}
	// As anydbver: Docker's own table of the namespace's containers.
	args := []string{"ps", "-a"}
	if len(cs) == 0 {
		args = append(args, "--filter", "name=^$")
	}
	for _, c := range cs {
		args = append(args, "--filter", "name=^"+c.Name+"$")
	}
	out, err := docker.Run(context.Background(), args...)
	fmt.Fprint(g.stdout, out)
	return err
}

func listCmd(g *globals) *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "list",
		Short: "List the containers of the namespace (docker ps), or with --json its nodes",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return listContainers(g, all) },
	}
	c.Flags().BoolVarP(&all, "all", "a", false, "list every namespace")
	// kubectl's spelling, which people type out of habit.
	c.Flags().BoolVarP(&all, "all-namespaces", "A", false, "same as --all")
	_ = c.Flags().MarkHidden("all-namespaces")
	return c
}

func destroyCmd(g *globals) *cobra.Command {
	var removeCache, dryRun bool
	var cachePrefix string
	c := &cobra.Command{
		Use:   "destroy [namespace]",
		Short: "Remove every node and the network of a namespace",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s := g.scope()
			if len(args) == 1 {
				s = docker.NewScope(g.user(), args[0])
			}
			start := time.Now()
			// Listed first, to say what was removed.
			before, _ := docker.List(context.Background(), s.User, s.Namespace)
			// Paused nodes are unpaused and chaos helpers removed first.
			_ = chaos.Release(context.Background(), s, dataDir())
			if err := k8s.DeleteClusters(context.Background(), s); err != nil {
				return err
			}
			if err := docker.Destroy(context.Background(), s); err != nil {
				return err
			}
			_ = state.Remove(dataDir(), s)
			if err := printDestroyed(g, s, before, time.Since(start)); err != nil {
				return err
			}
			if removeCache {
				return removeCaches(g, dryRun, cachePrefix)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&removeCache, "remove-cache", false, "also remove dbLaunch's images and download caches")
	c.Flags().BoolVar(&dryRun, "dry-run", false, "with --remove-cache, only print what would be removed")
	c.Flags().StringVar(&cachePrefix, "cache-prefix", "dblaunch/", "image repositories --remove-cache removes")
	_ = c.Flags().MarkHidden("cache-prefix")
	return c
}

// printDestroyed says what destroy removed: the nodes, the k3d clusters
// and how many containers in all, or that the namespace was empty.
func printDestroyed(g *globals, s docker.Scope, before []docker.Container, took time.Duration) error {
	var nodes []string
	seen := map[string]bool{}
	for _, c := range before {
		if c.Node != "" && !seen[c.Node] {
			seen[c.Node] = true
			nodes = append(nodes, c.Node)
		}
	}
	if g.json {
		if nodes == nil {
			nodes = []string{}
		}
		return g.printJSON(map[string]any{"namespace": s.Namespace, "nodes": nodes,
			"containers": len(before), "seconds": roundSeconds(took)})
	}
	if len(before) == 0 {
		fmt.Fprintf(g.stdout, "Namespace %s has no nodes: nothing to destroy.\n", s.Namespace)
		return nil
	}
	what := fmt.Sprintf("%d nodes (%s)", len(nodes), strings.Join(nodes, ", "))
	if len(nodes) == 1 {
		what = "1 node (" + nodes[0] + ")"
	}
	if extra := len(before) - len(nodes); extra > 0 {
		what += fmt.Sprintf(" and %d more containers (k3d, helpers)", extra)
	}
	fmt.Fprintf(g.stdout, "Destroyed namespace %s: %s, network %s. Took %.1f s.\n",
		s.Namespace, what, s.Network(), took.Seconds())
	return nil
}

func roundSeconds(d time.Duration) float64 {
	return float64(d.Round(100*time.Millisecond)) / float64(time.Second)
}

func execCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "exec [node] [-- command...]",
		Short: "Run a command, or a login shell, on a node",
		RunE: func(cmd *cobra.Command, args []string) error {
			node := "node0"
			dash := cmd.ArgsLenAtDash()
			before := args
			var command []string
			if dash >= 0 {
				before, command = args[:dash], args[dash:]
			}
			if len(before) > 1 {
				return exitf(plan.CodeError, "exec takes one node, then -- and the command")
			}
			if len(before) == 1 {
				node = before[0]
			}
			if err := needDocker(cmd.Context()); err != nil {
				return err
			}
			idx, ok := dsl.NodeIndex(node)
			if !ok {
				return exitf(plan.CodeError, "%q is not a node name", node)
			}
			if ctr := g.scope().Container(dsl.NodeName(idx)); nodeProvider(ctr) == plan.ProviderWindows {
				// PowerShell over SSH: Windows has no docker exec.
				code, err := windows.Interactive(cmd.Context(), ctr, command, isTerminal())
				if err != nil {
					return exitf(plan.CodeError, "Error: %v", err)
				}
				if code != 0 {
					return &ExitError{Code: code, Err: fmt.Errorf("")}
				}
				return nil
			}
			dargs := []string{"exec", "-i", "-u", "0"}
			if isTerminal() {
				dargs = append(dargs, "-t")
			}
			dargs = append(dargs, g.scope().Container(dsl.NodeName(idx)))
			if len(command) == 0 {
				command = []string{"/bin/bash", "--login"}
			} else if osNode(dargs[len(dargs)-1]) {
				// Run it in a login shell, as an interactive one would: the
				// profile sets PGUSER, PBM_MONGODB_URI, PATRONICTL_CONFIG_FILE
				// and PATH. "$@" passes the arguments through untouched.
				command = append([]string{"/bin/bash", "-lc", `exec "$@"`, "bash"}, command...)
			}
			code, err := docker.Interactive(append(dargs, command...)...)
			if err != nil {
				return err
			}
			if code != 0 {
				return &ExitError{Code: code, Err: fmt.Errorf("")}
			}
			return nil
		},
	}
}

func namespaceCmd(g *globals) *cobra.Command {
	c := &cobra.Command{Use: "namespace", Short: "Manage namespaces"}
	create := namespaceCreateCmd(g)
	list := &cobra.Command{
		Use:   "list",
		Short: "List namespaces",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cs, err := docker.List(context.Background(), g.user(), "")
			if err != nil {
				return err
			}
			count := map[string]int{}
			for _, x := range cs {
				count[x.Namespace]++
			}
			names := make([]string, 0, len(count))
			for n := range count {
				names = append(names, n)
			}
			sort.Strings(names)
			if g.json {
				type ns struct {
					Name  string `json:"name"`
					Nodes int    `json:"nodes"`
				}
				out := []ns{}
				for _, n := range names {
					out = append(out, ns{n, count[n]})
				}
				return g.printJSON(out)
			}
			for _, n := range names {
				unit := "nodes"
				if count[n] == 1 {
					unit = "node"
				}
				fmt.Fprintf(g.stdout, "%s\t%d %s\n", n, count[n], unit)
			}
			return nil
		},
	}
	del := &cobra.Command{
		Use:   "delete namespace...",
		Short: "Destroy namespaces",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, n := range args {
				s := docker.NewScope(g.user(), n)
				if err := docker.Destroy(context.Background(), s); err != nil {
					return err
				}
				_ = state.Remove(dataDir(), s)
			}
			return nil
		},
	}
	c.AddCommand(create, list, del)
	return c
}

func containerCmd(g *globals) *cobra.Command {
	c := &cobra.Command{Use: "container", Short: "Manage node containers"}
	c.AddCommand(
		containerCreateCmd(g),
		&cobra.Command{Use: "list", Short: "List the nodes of the namespace", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error { return listContainers(g, false) }},
	)
	return c
}

func everestCmd(g *globals) *cobra.Command {
	var nodes int
	var version string
	c := &cobra.Command{Use: "everest", Short: "Deploy Percona Everest on k3d",
		Long: `Deploy Percona Everest on a k3d cluster for the namespace, with the UI
forwarded to port 8080. As with anydbver, whatever the namespace runs is
removed first.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			s := g.scope()
			// anydbver's everest replaces the namespace: say what goes.
			if cs, err := docker.List(ctx, s.User, s.Namespace); err == nil && len(cs) > 0 {
				names := make([]string, 0, len(cs))
				for _, c := range cs {
					names = append(names, c.Name)
				}
				sort.Strings(names)
				fmt.Fprintf(g.stderr, "Removing namespace %s first: %s\n", s.Namespace, strings.Join(names, " "))
			}
			if err := k8s.DeleteClusters(ctx, s); err != nil {
				return err
			}
			if err := docker.Destroy(ctx, s); err != nil {
				return err
			}
			_ = state.Remove(dataDir(), s)
			if err := node.EnsureNetwork(ctx, s); err != nil {
				return err
			}
			t0 := time.Now()
			kc, err := k8s.InstallEverest(ctx, s, k8s.EverestOptions{Nodes: nodes, Version: version})
			if kc != "" {
				// Recorded even on failure, so verify and destroy see it.
				p := &plan.Plan{Namespace: s.Namespace, Nodes: []*plan.Node{{Name: k8s.EverestNode, Provider: plan.ProviderK8s,
					Components: []*plan.Component{
						{Keyword: "k3d", Options: map[string]string{"nodes": strconv.Itoa(nodes)}},
						{Keyword: "everest", Spec: version, Options: map[string]string{"version": version}},
					}}}}
				cmdline := commandLine()
				if serr := state.Save(dataDir(), s, &state.Namespace{User: s.User, Namespace: s.Namespace,
					Deployed: time.Now().UTC(), Command: cmdline, Plan: p}); serr != nil {
					fmt.Fprintln(g.stderr, "Warning: could not record the namespace:", serr)
				}
			}
			if err != nil {
				return exitf(plan.CodeError, "Error: everest: %v", err)
			}
			ver, _ := k8s.EverestCheck(ctx, kc)
			pwCmd := fmt.Sprintf("KUBECONFIG=%s kubectl -n %s get secret everest-accounts -o jsonpath='{.data.users\\.yaml}' | base64 -d", kc, k8s.EverestNamespace)
			if g.json {
				pw, _ := k8s.EverestPassword(ctx, kc)
				return g.printJSON(map[string]any{"namespace": s.Namespace, "ok": true, "everest_version": ver,
					"url": "http://localhost:8080", "user": "admin", "password": pw, "kubeconfig": kc,
					"seconds": time.Since(t0).Seconds()})
			}
			fmt.Fprintf(g.stdout, "Everest %s deployed in %.1fs\n", ver, time.Since(t0).Seconds())
			fmt.Fprintf(g.stdout, "Everest UI: http://localhost:8080\nUsername:   admin\nPassword:   %s\n", pwCmd)
			fmt.Fprintf(g.stdout, "Kubeconfig: %s\n", kc)
			return nil
		}}
	c.Flags().IntVar(&nodes, "nodes", 3, "k3d nodes")
	c.Flags().StringVar(&version, "version", "latest", "everest chart version")
	return c
}

// osNode reports whether a container is a real OS node (systemd, bash, the
// profile dbLaunch writes), as opposed to a vendor image.
func osNode(container string) bool { return nodeProvider(container) == plan.ProviderOS }

// nodeProvider returns the provider label of a node container, or "".
func nodeProvider(container string) string {
	out, err := docker.Run(context.Background(), "inspect", "-f", `{{index .Config.Labels "`+docker.LabelProvider+`"}}`, container)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

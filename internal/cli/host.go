package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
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
	tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAMESPACE\tNODE\tPROVIDER\tOS\tSTATE\tCONTAINER")
	for _, c := range cs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", c.Namespace, c.Node, c.Provider, c.OS, c.State, c.Name)
	}
	return tw.Flush()
}

func listCmd(g *globals) *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "list",
		Short: "List the nodes of the namespace",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return listContainers(g, all) },
	}
	c.Flags().BoolVarP(&all, "all", "a", false, "list every namespace")
	return c
}

func destroyCmd(g *globals) *cobra.Command {
	var removeCache bool
	c := &cobra.Command{
		Use:   "destroy [namespace]",
		Short: "Remove every node and the network of a namespace",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s := g.scope()
			if len(args) == 1 {
				s = docker.NewScope(g.user(), args[0])
			}
			// Paused nodes are unpaused and chaos helpers removed first.
			_ = chaos.Release(context.Background(), s, dataDir())
			if err := k8s.DeleteClusters(context.Background(), s); err != nil {
				return err
			}
			if err := docker.Destroy(context.Background(), s); err != nil {
				return err
			}
			_ = state.Remove(dataDir(), s)
			if removeCache {
				return notYet("destroy --remove-cache")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&removeCache, "remove-cache", false, "also remove cached node images")
	return c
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
			idx, ok := dsl.NodeIndex(node)
			if !ok {
				return exitf(plan.CodeError, "%q is not a node name", node)
			}
			dargs := []string{"exec", "-i", "-u", "0"}
			if isTerminal() {
				dargs = append(dargs, "-t")
			}
			dargs = append(dargs, g.scope().Container(dsl.NodeName(idx)))
			if len(command) == 0 {
				command = []string{"/bin/bash", "--login"}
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
	var osName string
	create := &cobra.Command{
		Use:   "create [namespace]",
		Short: "Create an empty namespace",
		Args:  cobra.MaximumNArgs(1),
		RunE:  func(cmd *cobra.Command, args []string) error { return notYet("namespace create") },
	}
	create.Flags().StringVar(&osName, "os", "el8", "OS of the first node")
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
				fmt.Fprintf(g.stdout, "%s\t%d nodes\n", n, count[n])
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
		&cobra.Command{Use: "create", Short: "Create empty nodes",
			RunE: func(cmd *cobra.Command, args []string) error { return notYet("container create") }},
		&cobra.Command{Use: "list", Short: "List the nodes of the namespace", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error { return listContainers(g, false) }},
	)
	return c
}

func shellCmd(g *globals) *cobra.Command {
	return &cobra.Command{Use: "shell", Short: "Open a tools shell with kubectl and helm for the namespace",
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("shell") }}
}

func testCmd(g *globals) *cobra.Command {
	var skipOS, registryCache string
	c := &cobra.Command{Use: "test <name|all|list>", Short: "Run the built-in deploy tests",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("test") }}
	c.Flags().StringVar(&skipOS, "skip-os", "", "comma separated OS names to skip")
	c.Flags().StringVar(&registryCache, "registry-cache", "", "registry mirror for k3d tests")
	return c
}

func playbookCmd(g *globals) *cobra.Command {
	return &cobra.Command{Use: "playbook", Short: "Run the configuration of the namespace again",
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("playbook") }}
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
				cmdline := append([]string{"dblaunch"}, os.Args[1:]...)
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

package cli

import (
	"context"
	"fmt"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/plan"
)

func listContainers(g *globals, all bool) error {
	ns := g.scope().Namespace
	if all {
		ns = ""
	}
	cs, err := docker.List(context.Background(), g.user(), ns)
	if err != nil {
		return err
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
			if err := docker.Destroy(context.Background(), s); err != nil {
				return err
			}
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
			dargs := []string{"exec", "-i"}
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
				if err := docker.Destroy(context.Background(), docker.NewScope(g.user(), n)); err != nil {
					return err
				}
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

func updateCmd(g *globals) *cobra.Command {
	return &cobra.Command{Use: "update [program]", Short: "Download the newest version catalogue",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("update") }}
}

func versionsCmd(g *globals) *cobra.Command {
	var osName, arch string
	var latest, all bool
	c := &cobra.Command{Use: "versions [software]", Short: "List the versions dblaunch can deploy",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("versions") }}
	c.Flags().StringVar(&osName, "os", "", "only this OS")
	c.Flags().StringVar(&arch, "arch", "", "only this architecture")
	c.Flags().BoolVar(&latest, "latest", false, "only the newest version of each series")
	c.Flags().BoolVar(&all, "all", false, "every version, end of life included")
	return c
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
	return &cobra.Command{Use: "everest", Short: "Deploy Percona Everest on k3d",
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("everest") }}
}

func chaosCmd(g *globals) *cobra.Command {
	return &cobra.Command{Use: "chaos", Short: "Inject network and process faults into nodes", Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error { return notYet("chaos") }}
}

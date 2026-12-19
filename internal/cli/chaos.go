package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/chaos"
	"github.com/zelmario/dblaunch/internal/dsl"
	"github.com/zelmario/dblaunch/internal/plan"
)

// chaosUIPort is the UI's default port. anydbver uses 8080, where
// `everest` also forwards its UI, so the two collided; --port still
// takes any value.
const chaosUIPort = 8081

func chaosCmd(g *globals) *cobra.Command {
	c := &cobra.Command{
		Use:    "chaos",
		Short:  "Inject network and process faults into nodes",
		Hidden: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if g.provider != "" && g.provider != "docker" {
				return exitf(plan.CodeError, "chaos: chaos currently supports only the docker provider (got %q)", g.provider)
			}
			return nil
		},
	}
	get := func() *chaos.Chaos { return chaos.New(g.scope(), dataDir()) }
	var ttl int

	link := &cobra.Command{
		Use:   "link [nodeA] [nodeB] [delay=100ms] [jitter=20ms] [loss=5%]",
		Short: "Shape traffic between two nodes, both ways, with netem",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, b, err := chaosPair(args[0], args[1])
			if err != nil {
				return err
			}
			p, err := chaos.ParseParams(args[2:])
			if err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			if err := get().SetLink(context.Background(), a, b, p, time.Duration(ttl)*time.Second); err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			return chaosSay(g, map[string]any{"a": a, "b": b, "params": p, "ttl": ttl}, "%s <-> %s: %s%s", a, b, p, ttlNote(ttl))
		},
	}
	link.Flags().IntVar(&ttl, "ttl", 3600, "seconds before every fault clears by itself, 0 for never")

	var pttl int
	partition := &cobra.Command{
		Use:   "partition [nodeA] [nodeB]",
		Short: "Drop all traffic between two nodes",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, b, err := chaosPair(args[0], args[1])
			if err != nil {
				return err
			}
			if err := get().SetLink(context.Background(), a, b, chaos.Params{"loss": "100%"}, time.Duration(pttl)*time.Second); err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			return chaosSay(g, map[string]any{"a": a, "b": b, "partitioned": true, "ttl": pttl}, "%s <-> %s: partitioned%s", a, b, ttlNote(pttl))
		},
	}
	partition.Flags().IntVar(&pttl, "ttl", 3600, "seconds before every fault clears by itself, 0 for never")

	measure := &cobra.Command{
		Use:   "measure [nodeA] [nodeB]",
		Short: "Ping nodeB from nodeA and print the round trip",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, b, err := chaosPair(args[0], args[1])
			if err != nil {
				return err
			}
			m, err := get().Measure(context.Background(), a, b)
			if err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			return chaosSay(g, m, "%s -> %s: %s", a, b, m)
		},
	}

	c.AddCommand(link, partition, measure)
	for _, action := range []string{"pause", "unpause", "kill", "start"} {
		action := action
		c.AddCommand(&cobra.Command{
			Use:   action + " [node]",
			Short: strings.ToUpper(action[:1]) + action[1:] + " a node's container",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				n, err := chaosNode(args[0])
				if err != nil {
					return err
				}
				if err := get().Action(context.Background(), action, n); err != nil {
					return exitf(plan.CodeError, "chaos: %v", err)
				}
				return chaosSay(g, map[string]string{"node": n, "action": action}, "%s: %s", n, action)
			},
		})
	}

	c.AddCommand(&cobra.Command{
		Use:   "clear",
		Short: "Remove every fault and helper of the namespace",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := get().Clear(context.Background()); err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			return chaosSay(g, map[string]bool{"cleared": true}, "cleared")
		},
	})

	c.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show each node's shaping",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ns, err := get().Status(context.Background())
			if err != nil {
				return exitf(plan.CodeError, "chaos: %v", err)
			}
			if g.json {
				return g.printJSON(ns)
			}
			tw := tabwriter.NewWriter(g.stdout, 0, 4, 2, ' ', 0)
			for _, n := range ns {
				tag := map[string]string{"active": "ACTIVE", "none": "no shaping", "unreachable": "unreachable"}[n.Shaping]
				fmt.Fprintf(tw, "%-12s ip=%-15s state=%-8s %s\n", n.Name, n.IP, n.State, tag)
				if n.Shaping == "active" {
					for _, l := range strings.Split(n.Qdisc, "\n") {
						fmt.Fprintf(tw, "  qdisc: %s\n", l)
					}
					for _, l := range strings.Split(n.Filter, "\n") {
						if strings.Contains(l, "match") {
							fmt.Fprintf(tw, "  filter: %s\n", strings.TrimSpace(l))
						}
					}
				}
			}
			return tw.Flush()
		},
	})

	var port, uttl, flux int
	ui := &cobra.Command{
		Use:   "ui",
		Short: "Serve a web page to shape links and break nodes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return get().ServeUI(context.Background(), chaos.UIOptions{Port: port, TTL: time.Duration(uttl) * time.Second,
				Flux: time.Duration(flux) * time.Second, Out: g.stdout, OpenBrowser: true})
		},
	}
	ui.Flags().IntVar(&port, "port", chaosUIPort, "port on 127.0.0.1")
	ui.Flags().IntVar(&uttl, "ttl", 3600, "seconds without a request from the page before everything clears")
	ui.Flags().IntVar(&flux, "flux", 0, "redraw ranged link values every this many seconds, 0 for off")
	c.AddCommand(ui)

	var after int
	var token string
	expire := &cobra.Command{
		Use: "expire", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return get().Expire(context.Background(), time.Duration(after)*time.Second, token)
		},
	}
	expire.Flags().IntVar(&after, "after", 3600, "")
	expire.Flags().StringVar(&token, "token", "", "")
	c.AddCommand(expire)
	return c
}

// chaosNode checks a node name; default is node0.
func chaosNode(s string) (string, error) {
	i, ok := dsl.NodeIndex(s)
	if !ok {
		return "", exitf(plan.CodeError, "chaos: %q is not a node name", s)
	}
	return dsl.NodeName(i), nil
}

func chaosPair(a, b string) (string, string, error) {
	na, err := chaosNode(a)
	if err != nil {
		return "", "", err
	}
	nb, err := chaosNode(b)
	if err != nil {
		return "", "", err
	}
	if na == nb {
		return "", "", exitf(plan.CodeError, "chaos: %s and %s are the same node", a, b)
	}
	return na, nb, nil
}

func ttlNote(ttl int) string {
	if ttl <= 0 {
		return ""
	}
	return fmt.Sprintf(" (every fault clears in %ds)", ttl)
}

func chaosSay(g *globals, v any, format string, a ...any) error {
	if g.json {
		return g.printJSON(v)
	}
	fmt.Fprintf(g.stdout, format+"\n", a...)
	return nil
}

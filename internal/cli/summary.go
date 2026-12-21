package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
	"github.com/zelmario/dblaunch/internal/state"
)

// Summary is what a namespace holds and how to get into it: every node
// with its address, and every service with its port, login and client.
type Summary struct {
	Namespace string        `json:"namespace"`
	Deployed  time.Time     `json:"deployed"`
	Command   []string      `json:"command,omitempty"`
	Nodes     []NodeSummary `json:"nodes"`
	// HostReachable is false when container addresses cannot be reached
	// from this host (Docker Desktop): only published ports can.
	HostReachable bool `json:"host_reachable"`
}

// NodeSummary is one node of a Summary.
type NodeSummary struct {
	Node       string             `json:"node"`
	Container  string             `json:"container,omitempty"`
	Provider   string             `json:"provider"`
	OS         string             `json:"os,omitempty"`
	IP         string             `json:"ip,omitempty"`
	State      string             `json:"state,omitempty"`
	Components []ComponentSummary `json:"components"`
	Kubeconfig string             `json:"kubeconfig,omitempty"`
}

// ComponentSummary is one keyword of a node.
type ComponentSummary struct {
	Keyword   string            `json:"keyword"`
	Version   string            `json:"version,omitempty"`
	Endpoints []EndpointSummary `json:"endpoints,omitempty"`
	Logins    []k8s.Login       `json:"logins,omitempty"`
}

// EndpointSummary is a recipes.Endpoint with its addresses filled in.
type EndpointSummary struct {
	recipes.Endpoint
	Address string `json:"address,omitempty"` // node IP and port, or a URL
	Host    string `json:"host,omitempty"`    // published on this host, when it is
}

func infoCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show the nodes of the namespace with their addresses, logins and clients",
		Long: `Show what the namespace runs and how to get into it: each node's address,
and each service's port, user, password and client command. Passwords of
Kubernetes operators are read from the cluster. deploy prints the same
summary when it finishes.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ns, err := state.Load(dataDir(), g.scope())
			if errors.Is(err, state.ErrNone) {
				return exitf(plan.CodeError, "Error: nothing was deployed in namespace %s from this host", g.scope().Namespace)
			}
			if err != nil {
				return err
			}
			sum := buildSummary(context.Background(), g.scope(), ns)
			if g.json {
				return g.printJSON(sum)
			}
			printSummary(g.stdout, sum)
			return nil
		},
	}
}

func buildSummary(ctx context.Context, s docker.Scope, ns *state.Namespace) *Summary {
	sum := &Summary{Namespace: ns.Namespace, Deployed: ns.Deployed, Command: ns.Command, HostReachable: hostReachable(ctx)}
	for _, n := range ns.Plan.Nodes {
		ctr := s.Container(n.Name)
		node := NodeSummary{Node: n.Name, Provider: n.Provider, OS: n.OS}
		var published map[string]string
		if n.Provider == plan.ProviderK8s {
			node.Kubeconfig = k8s.KubeconfigPath(k8s.ClusterName(s, n.Name))
		} else {
			node.Container = ctr
			node.IP, node.State, published = inspectNode(ctx, ctr, s.Network())
		}
		for _, c := range n.Components {
			cs := ComponentSummary{Keyword: c.Keyword, Version: componentVersion(c)}
			if n.Provider == plan.ProviderK8s {
				if fileExists(node.Kubeconfig) {
					cs.Logins = k8s.Access(ctx, node.Kubeconfig, c)
				}
			} else {
				for _, e := range recipes.Access(n, c) {
					es := EndpointSummary{Endpoint: e}
					if e.Port > 0 && node.IP != "" {
						es.Address = address(e, node.IP, e.Port)
					}
					if hp, ok := published[strconv.Itoa(e.Port)]; ok && e.Port > 0 {
						h, p, _ := net.SplitHostPort(hp)
						if h == "" || h == "0.0.0.0" || h == "::" {
							h = "localhost"
						}
						port, _ := strconv.Atoi(p)
						es.Host = address(e, h, port)
					}
					cs.Endpoints = append(cs.Endpoints, es)
				}
			}
			node.Components = append(node.Components, cs)
		}
		sum.Nodes = append(sum.Nodes, node)
	}
	return sum
}

func address(e recipes.Endpoint, host string, port int) string {
	hp := net.JoinHostPort(host, strconv.Itoa(port))
	if e.Scheme == "" {
		return hp
	}
	return e.Scheme + "://" + hp + e.Path
}

func componentVersion(c *plan.Component) string {
	switch {
	case c.Release != nil:
		return c.Release.Version
	case c.Image != "":
		return c.Image
	}
	return c.Spec
}

// inspectNode returns a container's address on the namespace network, its
// state, and its published ports (container port to host:port).
func inspectNode(ctx context.Context, ctr, network string) (ip, st string, ports map[string]string) {
	out, err := docker.Run(ctx, "inspect", "-f", "{{json .State.Status}}|{{json .NetworkSettings}}", ctr)
	if err != nil {
		return "", "", nil
	}
	status, settings, _ := strings.Cut(strings.TrimSpace(out), "|")
	_ = json.Unmarshal([]byte(status), &st)
	var ns struct {
		Networks map[string]struct{ IPAddress string }
		Ports    map[string][]struct{ HostIp, HostPort string }
	}
	if json.Unmarshal([]byte(settings), &ns) != nil {
		return "", st, nil
	}
	ip = ns.Networks[network].IPAddress
	ports = map[string]string{}
	for k, binds := range ns.Ports {
		if len(binds) == 0 {
			continue
		}
		p, _, _ := strings.Cut(k, "/")
		ports[p] = net.JoinHostPort(binds[0].HostIp, binds[0].HostPort)
	}
	return ip, st, ports
}

// hostReachable reports whether this host can open connections to
// container addresses. Docker Desktop runs containers in a VM, so only
// published ports reach them.
func hostReachable(ctx context.Context) bool {
	out, err := docker.Run(ctx, "info", "-f", "{{.OperatingSystem}}")
	return err != nil || !strings.Contains(out, "Docker Desktop")
}

func printSummary(w io.Writer, sum *Summary) {
	fmt.Fprintf(w, "\nNamespace %s, deployed %s\n", sum.Namespace, sum.Deployed.Local().Format("2006-01-02 15:04"))
	nodes := append([]NodeSummary(nil), sum.Nodes...)
	sort.SliceStable(nodes, func(i, j int) bool { return nodeOrder(nodes[i].Node) < nodeOrder(nodes[j].Node) })
	// One table for every node, so columns line up across nodes; a row
	// with only a first cell is a node heading.
	var rows [][3]string
	for _, n := range nodes {
		if len(n.Components) == 0 {
			continue
		}
		var kws []string
		for _, c := range n.Components {
			kws = append(kws, strings.TrimSpace(c.Keyword+" "+c.Version))
		}
		where := n.OS
		switch n.Provider {
		case plan.ProviderImage:
			where = "image"
		case plan.ProviderK8s:
			where = "k3d"
		}
		head := n.Node + " (" + where
		if n.IP != "" {
			head += ", " + n.IP
		}
		if n.State != "" && n.State != "running" {
			head += ", " + strings.ToUpper(n.State)
		}
		rows = append(rows, [3]string{head + "): " + strings.Join(kws, ", ")})
		if n.Kubeconfig != "" {
			rows = append(rows, [3]string{"  kubeconfig", n.Kubeconfig, "dblaunch shell " + n.Node})
		}
		for _, c := range n.Components {
			for _, e := range c.Endpoints {
				addr := e.Address
				if e.Host != "" {
					if addr != "" && sum.HostReachable {
						addr += ", "
					} else {
						addr = ""
					}
					addr += e.Host + " from this host"
				}
				var extra []string
				if e.User != "" || e.Password != "" {
					extra = append(extra, login(e.User, e.Password))
				}
				if e.Note != "" {
					extra = append(extra, e.Note)
				}
				if e.Client != "" {
					extra = append(extra, "dblaunch exec "+n.Node+" -- "+e.Client)
				}
				rows = append(rows, [3]string{"  " + e.Name, addr, strings.Join(extra, "; ")})
			}
			for _, l := range c.Logins {
				where := l.Namespace
				if l.Service != "" {
					where = l.Service + " in " + l.Namespace
				}
				line := ""
				if l.User != "" || l.Password != "" {
					line = login(l.User, l.Password)
				}
				rows = append(rows, [3]string{"  " + l.Name, where, line})
				if l.Client != "" {
					rows = append(rows, [3]string{"", "", l.Client})
				}
			}
		}
	}
	w0, w1 := 0, 0
	for _, r := range rows {
		if r[1] == "" && r[2] == "" {
			continue
		}
		w0, w1 = max(w0, runeLen(r[0])), max(w1, runeLen(r[1]))
	}
	for _, r := range rows {
		if r[1] == "" && r[2] == "" {
			fmt.Fprintf(w, "\n%s\n", r[0])
			continue
		}
		fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("%-*s  %-*s  %s", w0, r[0], w1, r[1], r[2]), " "))
	}
	if !sum.HostReachable {
		fmt.Fprintln(w, "\nDocker Desktop: node addresses are reachable from other nodes, not from this host.\nUse dblaunch exec, or publish a port with expose= (pmm takes port=).")
	}
}

func login(user, pass string) string {
	if user == "" {
		return "password " + pass
	}
	if pass == "" {
		return user
	}
	return user + " / " + pass
}

func nodeOrder(name string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(name, "node"))
	if err != nil {
		return 1 << 30
	}
	return n
}

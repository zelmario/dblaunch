package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zelmario/dblaunch/internal/windows"
	"io"
	"net"
	"net/url"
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
	// ReplicaSets are the MongoDB replica sets, with the connection string
	// that reaches all their members.
	ReplicaSets []ReplicaSetSummary `json:"replica_sets,omitempty"`
}

// ReplicaSetSummary is one MongoDB replica set of a Summary.
type ReplicaSetSummary struct {
	Name   string   `json:"name"`
	Nodes  []string `json:"nodes"`
	URI    string   `json:"uri"`
	Client string   `json:"client"` // mongosh, or mongo before 6.0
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
	// Windows is how to reach the desktop of a Windows node.
	Windows *WindowsAccess `json:"windows,omitempty"`
}

// WindowsAccess is the desktop of a Windows node, published on this host.
type WindowsAccess struct {
	RemoteDesktop string `json:"remote_desktop,omitempty"` // host:port for an RDP client
	Browser       string `json:"browser,omitempty"`        // URL of the screen in a browser
	User          string `json:"user"`
	Password      string `json:"password"`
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
	members := map[string][]rsMember{}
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
		if n.Provider == plan.ProviderWindows && node.State == "running" {
			node.Windows = &WindowsAccess{User: windows.User, Password: windows.Password,
				RemoteDesktop: localhost(published[windows.PortRDP])}
			if web := localhost(published[windows.PortWeb]); web != "" {
				node.Windows.Browser = "http://" + web + "/"
			}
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
			if rs := c.Get("replica-set"); rs != "" {
				for _, e := range cs.Endpoints {
					if e.Name == "MongoDB" && node.IP != "" {
						members[rs] = append(members[rs], rsMember{n.Name, net.JoinHostPort(node.IP, strconv.Itoa(e.Port)), e.User, e.Password, e.Client})
					}
				}
			}
		}
		sum.Nodes = append(sum.Nodes, node)
	}
	var names []string
	for rs := range members {
		names = append(names, rs)
	}
	sort.Strings(names)
	for _, rs := range names {
		m := members[rs]
		r := ReplicaSetSummary{Name: rs, Client: m[0].client}
		var hosts []string
		for _, x := range m {
			r.Nodes = append(r.Nodes, x.node)
			hosts = append(hosts, x.addr)
		}
		u := url.URL{Scheme: "mongodb", Host: strings.Join(hosts, ","), Path: "/",
			RawQuery: "replicaSet=" + url.QueryEscape(rs) + "&authSource=admin"}
		if m[0].user != "" {
			u.User = url.UserPassword(m[0].user, m[0].pass)
		}
		r.URI = u.String()
		sum.ReplicaSets = append(sum.ReplicaSets, r)
	}
	return sum
}

type rsMember struct{ node, addr, user, pass, client string }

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
		if strings.Contains(err.Error(), "No such object") || strings.Contains(err.Error(), "No such container") {
			// The deploy failed before creating it, or it was removed:
			// info must not offer logins to a node that is not there.
			return "", "not created", nil
		}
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

// printSummary prints, per node, how to get in: the command that opens a
// client, where the service listens with its login, and the node shell.
// dblaunchCmd is the dblaunch command for a namespace: the commands the
// summary prints must reach this namespace, not the default one.
func dblaunchCmd(ns string) string {
	if ns == "" || ns == docker.DefaultNamespace {
		return "dblaunch"
	}
	return "dblaunch -n " + ns
}

func printSummary(w io.Writer, sum *Summary) {
	dbl := dblaunchCmd(sum.Namespace)
	fmt.Fprintf(w, "\nNamespace %s, deployed %s\n", sum.Namespace, sum.Deployed.Local().Format("2006-01-02 15:04"))
	nodes := append([]NodeSummary(nil), sum.Nodes...)
	sort.SliceStable(nodes, func(i, j int) bool { return nodeOrder(nodes[i].Node) < nodeOrder(nodes[j].Node) })
	// One table for every node, so values line up across nodes; a row
	// without a value is a heading.
	var rows [][2]string
	row := func(label, value string) { rows = append(rows, [2]string{"  " + label + ":", value}) }
	for _, n := range nodes {
		if len(n.Components) == 0 && n.Windows == nil {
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
		if len(kws) == 0 {
			kws = []string{"Windows only"}
		}
		rows = append(rows, [2]string{head + "): " + strings.Join(kws, ", ")})
		for _, c := range n.Components {
			for _, e := range c.Endpoints {
				if e.Client != "" {
					label := "To connect to " + e.Name
					if e.Port == 0 || e.Scheme != "" {
						label = strings.TrimSuffix(e.Name, " REST API") + " status"
					}
					row(label, dbl+" exec "+n.Node+" -- "+e.Client)
				}
				var info []string
				addr := e.Address
				if e.Host != "" {
					if addr == "" || !sum.HostReachable {
						addr = e.Host + " from this host"
					} else {
						addr += ", " + e.Host + " from this host"
					}
				}
				if addr != "" {
					info = append(info, addr)
				}
				if e.User != "" || e.Password != "" {
					info = append(info, login(e.User, e.Password))
				}
				if e.Note != "" {
					info = append(info, e.Note)
				}
				if len(info) > 0 {
					row(e.Name, strings.Join(info, ", "))
				}
			}
			for _, l := range c.Logins {
				if l.Client != "" {
					row("To connect to "+l.Name, l.Client)
				}
				where := "Kubernetes namespace " + l.Namespace
				if l.Service != "" {
					where = l.Service + " in Kubernetes namespace " + l.Namespace
				}
				if l.User != "" || l.Password != "" {
					where += ", " + login(l.User, l.Password)
				}
				row(l.Name, where)
			}
		}
		if w := n.Windows; w != nil {
			row("To open PowerShell on the node", dbl+" exec "+n.Node)
			if w.RemoteDesktop != "" {
				row("Remote Desktop", w.RemoteDesktop+" from this host, "+login(w.User, w.Password))
			}
			if w.Browser != "" {
				row("Screen in a browser", w.Browser)
			}
			continue
		}
		if n.Kubeconfig != "" {
			row("Kubeconfig", n.Kubeconfig)
			row("To use kubectl", dbl+" shell "+n.Node)
		} else if n.Container != "" {
			row("To open a shell on the node", dbl+" exec "+n.Node)
		}
	}
	for _, r := range sum.ReplicaSets {
		rows = append(rows, [2]string{"Replica set " + r.Name + " (" + strings.Join(r.Nodes, ", ") + ")"})
		row("To connect to the replica set", dbl+" exec "+r.Nodes[0]+" -- "+r.Client+" "+shellQuote(r.URI))
	}
	w0 := 0
	for _, r := range rows {
		if r[1] != "" {
			w0 = max(w0, runeLen(r[0]))
		}
	}
	for _, r := range rows {
		if r[1] == "" {
			fmt.Fprintf(w, "\n%s\n", r[0])
			continue
		}
		fmt.Fprintf(w, "%-*s  %s\n", w0, r[0], r[1])
	}
	// Only nodes with an address are concerned: a k3d node is reached
	// through kubectl.
	osNodes := false
	for _, n := range sum.Nodes {
		osNodes = osNodes || n.Kubeconfig == ""
	}
	if !sum.HostReachable && osNodes {
		fmt.Fprintf(w, "\nDocker Desktop: node addresses are reachable from other nodes, not from this host.\nUse %s exec, or publish a port with expose= (pmm takes port=).\n", dbl)
	}
}

// shellQuote quotes s for a POSIX shell when it needs it.
func shellQuote(s string) string {
	if strings.IndexFunc(s, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:@%+=,", r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// localhost turns a published 127.0.0.1:port into localhost:port.
func localhost(hp string) string {
	if hp == "" {
		return ""
	}
	_, p, _ := net.SplitHostPort(hp)
	return "localhost:" + p
}

func login(user, pass string) string {
	switch {
	case user == "":
		return "password " + pass
	case pass == "":
		return "user " + user
	}
	return "user " + user + ", password " + pass
}

func nodeOrder(name string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(name, "node"))
	if err != nil {
		return 1 << 30
	}
	return n
}

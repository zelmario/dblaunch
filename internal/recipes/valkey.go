package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Valkey from its image (valkey:<tag>,docker-image), as anydbver offers
// it: requirepass and masterauth with the default password, port 6379,
// master=nodeN makes a replica, sentinel adds a Sentinel on 26379 that
// monitors the master as "mymaster". cluster starts cluster mode, and,
// unlike anydbver, dblaunch also creates the cluster: nodes without
// master= share the slots, nodes with master= replicate one of them.
// root runs valkey-cli without a password (REDISCLI_AUTH is set).
func init() {
	registerFast("valkey", FastRecipe{Image: "valkey/valkey", Run: valkeyFastRun, Steps: valkeySteps, Checks: valkeyChecks})
}

func valkeyCluster(c *plan.Component) bool { return c.Has("cluster") }

// valkeyMaster follows master= to the node at the top of the chain.
func valkeyMaster(x *Ctx, name string) string {
	seen := map[string]bool{}
	for !seen[name] {
		seen[name] = true
		c := componentOf(x.Node(name), isValkey)
		if c == nil || c.Get("master") == "" {
			return name
		}
		name = c.Get("master")
	}
	return name
}

func isValkey(kw string) bool { return kw == "valkey" }

func valkeyFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	pass := c.Get("password")
	env = []string{"REDISCLI_AUTH=" + pass, "VALKEYCLI_AUTH=" + pass}
	var conf strings.Builder
	fmt.Fprintf(&conf, "bind 0.0.0.0\nport 6379\nprotected-mode no\ndir /data\nrequirepass %q\nmasterauth %q\n", pass, pass)
	fmt.Fprintf(&conf, "replica-announce-ip %s\n", n.Name)
	// Replicas sync at once instead of after the default 5 s wait for
	// more replicas to join the same transfer.
	conf.WriteString("repl-diskless-sync-delay 0\n")
	if valkeyCluster(c) {
		conf.WriteString("cluster-enabled yes\ncluster-config-file nodes.conf\ncluster-node-timeout 5000\ncluster-announce-hostname " + n.Name + "\ncluster-preferred-endpoint-type hostname\n")
	} else if m := c.Get("master"); m != "" {
		fmt.Fprintf(&conf, "replicaof %s 6379\n", m)
	}
	script := fmt.Sprintf("set -e\nmkdir -p /data\nprintf '%%s' %s > /data/valkey.conf\n", shellQuote(conf.String()))
	if c.Has("sentinel") && !valkeyCluster(c) {
		master := valkeyMaster(x, n.Name)
		sent := fmt.Sprintf("port 26379\nsentinel resolve-hostnames yes\nsentinel announce-hostnames yes\nsentinel announce-ip %s\n"+
			"sentinel monitor mymaster %s 6379 2\nsentinel auth-pass mymaster %q\nsentinel down-after-milliseconds mymaster 10000\n",
			n.Name, master, pass)
		script += fmt.Sprintf("printf '%%s' %s > /data/sentinel.conf\nvalkey-sentinel /data/sentinel.conf --daemonize yes\n", shellQuote(sent))
	}
	script += "exec valkey-server /data/valkey.conf \"$@\"\n"
	return env, []string{"--entrypoint", "/bin/sh"}, []string{"-c", script}
}

func valkeyCLI(args string) string { return "valkey-cli --no-auth-warning " + args }

func valkeySteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			return waitFor(ctx, time.Minute, 100*time.Millisecond, func(ctx context.Context) (bool, string, error) {
				out, _ := x.Exec(ctx, n.Name, valkeyCLI("ping")+" 2>&1 || true")
				return strings.TrimSpace(out) == "PONG", "valkey-cli ping: " + strings.TrimSpace(out), nil
			})
		},
	})
	if valkeyCluster(c) {
		valkeyClusterSteps(g, x, n, c)
		return
	}
	m := c.Get("master")
	if m == "" {
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, StepID(m, c.Keyword, "configure")},
		Run:  func(ctx context.Context) error { return valkeyVerifyReplica(ctx, x, n.Name, valkeyMaster(x, n.Name)) },
	})
}

// valkeyVerifyReplica proves the replica's link is up and that a key
// written on the master is read on the replica.
func valkeyVerifyReplica(ctx context.Context, x *Ctx, replica, master string) error {
	if err := waitFor(ctx, time.Minute, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, valkeyCLI("info replication"))
		if err != nil {
			return false, "", err
		}
		return strings.Contains(out, "master_link_status:up"), "replication link is not up", nil
	}); err != nil {
		return err
	}
	key := "dblaunch_verify_" + replica
	if _, err := x.Exec(ctx, master, valkeyCLI("set "+key+" ok >/dev/null")); err != nil {
		return err
	}
	err := waitFor(ctx, 30*time.Second, 100*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, valkeyCLI("get "+key))
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == "ok", "key not replicated yet", nil
	})
	_, _ = x.Exec(ctx, master, valkeyCLI("del "+key+" >/dev/null"))
	return err
}

// valkeyClusterMembers returns the cluster's masters and replicas, in
// node order. Every valkey node with cluster belongs to one cluster.
func valkeyClusterMembers(x *Ctx) (masters, replicas []string) {
	for _, n := range x.Plan.Nodes {
		c := componentOf(n, isValkey)
		if c == nil || !valkeyCluster(c) {
			continue
		}
		if c.Get("master") == "" {
			masters = append(masters, n.Name)
		} else {
			replicas = append(replicas, n.Name)
		}
	}
	return masters, replicas
}

func valkeyClusterSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	masters, replicas := valkeyClusterMembers(x)
	if len(masters) == 0 || masters[0] != n.Name {
		return
	}
	// The first master creates the cluster once every member answers.
	var deps []string
	for _, m := range append(append([]string(nil), masters...), replicas...) {
		deps = append(deps, StepID(m, c.Keyword, "configure"))
	}
	create := StepID(n.Name, c.Keyword, "cluster")
	g.Add(engine.Step{
		ID: create, Node: n.Name, Deps: deps, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			if len(masters) < 3 {
				return fmt.Errorf("a Valkey cluster needs at least 3 nodes without master=, this deploy has %d", len(masters))
			}
			var hosts []string
			for _, m := range masters {
				hosts = append(hosts, m+":6379")
			}
			script := `if ! ` + valkeyCLI("cluster info") + ` | grep -q 'cluster_state:ok'; then
  ` + valkeyCLI("--cluster create "+strings.Join(hosts, " ")+" --cluster-yes") + ` >/tmp/dblaunch-cluster.log 2>&1 || { tail -20 /tmp/dblaunch-cluster.log; exit 1; }
fi
`
			for _, r := range replicas {
				m := valkeyMaster(x, r)
				script += fmt.Sprintf(`id=$(%[1]s)
if ! %[2]s | grep -q 'myself,slave'; then
  %[3]s >>/tmp/dblaunch-cluster.log 2>&1 || { tail -20 /tmp/dblaunch-cluster.log; exit 1; }
fi
`, valkeyCLI("-h "+m+" cluster myid"), valkeyCLI("-h "+r+" cluster nodes"),
					valkeyCLI("--cluster add-node "+r+":6379 "+m+":6379 --cluster-slave --cluster-master-id $id"))
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{create}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			return valkeyVerifyCluster(ctx, x, n.Name, len(masters)+len(replicas))
		},
	})
}

// valkeyVerifyCluster proves the cluster has every node, all slots, and
// that keys spread over the slots are written and read back.
func valkeyVerifyCluster(ctx context.Context, x *Ctx, node string, size int) error {
	err := waitFor(ctx, time.Minute, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, valkeyCLI("cluster info"))
		if err != nil {
			return false, "", err
		}
		info := map[string]string{}
		for _, line := range strings.Split(out, "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
				info[k] = v
			}
		}
		ok := info["cluster_state"] == "ok" && info["cluster_slots_assigned"] == "16384" &&
			info["cluster_known_nodes"] == fmt.Sprint(size)
		return ok, fmt.Sprintf("state %s, %s slots, %s of %d nodes", info["cluster_state"],
			info["cluster_slots_assigned"], info["cluster_known_nodes"], size), nil
	})
	if err != nil {
		return err
	}
	k := "dblaunch_verify_" + node + "_$i"
	_, err = x.Exec(ctx, node, "for i in $(seq 1 30); do "+valkeyCLI("-c set "+k+" $i")+" >/dev/null; done\n"+
		"for i in $(seq 1 30); do [ \"$("+valkeyCLI("-c get "+k)+")\" = \"$i\" ] || { echo \"key $i not read back\"; exit 1; }; "+
		valkeyCLI("-c del "+k)+" >/dev/null; done")
	return err
}

func valkeyChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	checks := []Check{{Name: "root runs valkey-cli without a password", Run: func(ctx context.Context) error {
		out, err := x.Exec(ctx, n.Name, valkeyCLI("ping"))
		if err == nil && strings.TrimSpace(out) != "PONG" {
			err = fmt.Errorf("ping: %s", strings.TrimSpace(out))
		}
		return err
	}}}
	switch {
	case valkeyCluster(c):
		masters, replicas := valkeyClusterMembers(x)
		checks = append(checks, Check{Name: fmt.Sprintf("cluster of %d nodes serves all slots", len(masters)+len(replicas)),
			Run: func(ctx context.Context) error {
				return valkeyVerifyCluster(ctx, x, n.Name, len(masters)+len(replicas))
			}})
	case c.Get("master") != "":
		m := valkeyMaster(x, n.Name)
		checks = append(checks, Check{Name: "replicates from " + m, Run: func(ctx context.Context) error {
			return valkeyVerifyReplica(ctx, x, n.Name, m)
		}})
	}
	if c.Has("sentinel") && !valkeyCluster(c) {
		checks = append(checks, Check{Name: "sentinel monitors mymaster", Run: func(ctx context.Context) error {
			out, err := x.Exec(ctx, n.Name, "valkey-cli -p 26379 sentinel get-master-addr-by-name mymaster")
			if err == nil && strings.TrimSpace(out) == "" {
				err = fmt.Errorf("sentinel does not know mymaster")
			}
			return err
		}})
	}
	return checks
}

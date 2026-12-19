package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// HAProxy in front of a Galera cluster (PXC or MariaDB), as anydbver
// does it: haproxy-galera:node1,node2,node3 listens on 3306, balances
// round robin, and shows statistics on 8404 (/stats). Backends that run
// clustercheck are checked over HTTP on 9200, as in anydbver; others get
// a TCP check, so a cluster without clustercheck still serves traffic
// (anydbver marks such backends DOWN). percona-haproxy[:version] on the
// node installs Percona's build instead of the OS package.
func init() {
	register("haproxy-galera", Recipe{Image: haproxyGaleraImage, Steps: haproxyGaleraSteps, Checks: haproxyGaleraChecks})
	register("percona-haproxy", Recipe{Image: perconaHAProxyImage})
}

func perconaHAProxyImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	if hasKeyword(n, "haproxy-pg") || hasKeyword(n, "haproxy-patroni") {
		// Those keywords install Percona's HAProxy themselves.
		return images.Install{}, nil
	}
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	return images.Install{Repo: r.Repo, Packages: r.Packages,
		Post: []string{"systemctl disable haproxy 2>/dev/null || true"}}, nil
}

func haproxyGaleraImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	if hasKeyword(n, "percona-haproxy") {
		return images.Install{}, nil
	}
	return images.Install{Packages: []string{"haproxy"},
		Post: []string{"systemctl disable haproxy 2>/dev/null || true"}}, nil
}

func isGalera(kw string) bool { return isPXC(kw) || isMariaDB(kw) }

// haproxyBackends returns the backend nodes, the steps they are ready
// after, and whether every backend answers clustercheck.
func haproxyBackends(x *Ctx, c *plan.Component) (deps []string, httpchk bool) {
	httpchk = len(c.Nodes) > 0
	for _, b := range c.Nodes {
		bc := componentOf(x.Node(b), isGalera)
		if bc == nil {
			httpchk = false
			continue
		}
		deps = append(deps, StepID(b, bc.Keyword, "configure"))
		if isPXC(bc.Keyword) && bc.Has("clustercheck") {
			deps = append(deps, StepID(b, bc.Keyword, "clustercheck"))
		} else {
			httpchk = false
		}
	}
	return deps, httpchk
}

func haproxyGaleraConfig(c *plan.Component, httpchk bool) string {
	var b strings.Builder
	b.WriteString(`global
    maxconn 4096
defaults
    mode tcp
    retries 3
    option redispatch
    timeout connect 5s
    timeout client 30m
    timeout server 30m
    timeout check 5s
frontend stats
    mode http
    bind *:8404
    stats enable
    stats uri /stats
    stats refresh 10s
listen mysql-cluster
    bind *:3306
    mode tcp
    balance roundrobin
`)
	check := "check"
	if httpchk {
		b.WriteString("    option httpchk\n    http-check expect status 200\n")
		check = "check port 9200"
	}
	b.WriteString("    default-server inter 3s fall 3 rise 2 on-marked-down shutdown-sessions\n")
	for i, n := range c.Nodes {
		fmt.Fprintf(&b, "    server db%d %s:3306 %s\n", i+1, n, check)
	}
	return b.String()
}

func haproxyGaleraSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	deps, httpchk := haproxyBackends(x, c)
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: append(deps, BootStep(n.Name)), Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`mkdir -p /etc/haproxy
cat > /etc/haproxy/haproxy.cfg <<'DBLAUNCH_HAPROXY'
%sDBLAUNCH_HAPROXY
systemctl enable haproxy >/dev/null 2>&1
systemctl restart haproxy || { journalctl -u haproxy --no-pager | tail -15; exit 1; }
haproxy -v >/dev/null
`, haproxyGaleraConfig(c, httpchk))
			if _, err := x.Exec(ctx, n.Name, script); err != nil {
				return err
			}
			return haproxyWaitUp(ctx, x, n.Name, len(c.Nodes))
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{configure}, Timeout: time.Minute,
		Run: func(ctx context.Context) error { return haproxyQuery(ctx, x, n.Name, c) },
	})
}

// haproxyWaitUp waits until the stats page shows want backends UP.
func haproxyWaitUp(ctx context.Context, x *Ctx, node string, want int) error {
	return waitFor(ctx, 90*time.Second, 500*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, `curl -s 'http://127.0.0.1:8404/stats;csv' | awk -F, '$1=="mysql-cluster" && $2!="FRONTEND" && $2!="BACKEND" {print $2, $18}'`)
		if err != nil {
			return false, "", err
		}
		up := strings.Count(out, " UP")
		return up >= want, fmt.Sprintf("backends: %s", strings.Join(strings.Fields(out), " ")), nil
	})
}

// haproxyQuery proves a query through HAProxy reaches a backend: it is
// sent from the first backend, which has the client and root's login.
func haproxyQuery(ctx context.Context, x *Ctx, node string, c *plan.Component) error {
	if len(c.Nodes) == 0 {
		return fmt.Errorf("haproxy-galera has no backends")
	}
	out, err := x.Exec(ctx, c.Nodes[0], fmt.Sprintf("mysql -h %s -P 3306 -N -e 'SELECT @@hostname'", node))
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "" {
		return fmt.Errorf("no answer through HAProxy on %s", node)
	}
	return nil
}

func haproxyGaleraChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{
		{Name: fmt.Sprintf("%d backends UP", len(c.Nodes)), Run: func(ctx context.Context) error {
			return haproxyWaitUp(ctx, x, n.Name, len(c.Nodes))
		}},
		{Name: "a query through port 3306 reaches the cluster", Run: func(ctx context.Context) error {
			return haproxyQuery(ctx, x, n.Name, c)
		}},
	}
}

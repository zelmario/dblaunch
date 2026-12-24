package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// PostgreSQL proxies, as in anydbver: pgbouncer:nodeN pools connections
// to the first node of its list on 6432; haproxy-patroni:a,b,c routes
// 5432 to Patroni's leader and 5433 to its replicas with Patroni's REST
// checks; haproxy-pg:a,b,c does the same with the clustercheck service
// that pg/ppg,clustercheck runs on port 9200. A haproxy-pg backend gets
// clustercheck without asking for it, and a Patroni backend is checked
// through Patroni's REST API on 8008, which answers the same requests.
func init() {
	register("pgbouncer", Recipe{Image: pgbouncerImage, Steps: pgbouncerSteps, Checks: pgbouncerChecks})
	register("haproxy-patroni", Recipe{Image: pgHAProxyImage, Steps: pgHAProxySteps, Checks: pgHAProxyChecks})
	register("haproxy-pg", Recipe{Image: pgHAProxyImage, Steps: pgHAProxySteps, Checks: pgHAProxyChecks})
}

// planPG returns the first PostgreSQL component of the plan among nodes,
// or of the whole plan; it decides the tools repository and password.
func planPG(p *plan.Plan, nodes []string) *plan.Component {
	for _, name := range nodes {
		for _, n := range p.Nodes {
			if n.Name == name {
				if c := componentOf(n, isPostgres); c != nil {
					return c
				}
			}
		}
	}
	for _, n := range p.Nodes {
		if c := componentOf(n, isPostgres); c != nil {
			return c
		}
	}
	return nil
}

func pgMajorOr(c *plan.Component) string {
	if c == nil {
		return "17"
	}
	return pgMajor(c)
}

func pgPassword(c *plan.Component) string {
	if c == nil || c.Get("password") == "" {
		return keywords.DefaultPassword
	}
	return c.Get("password")
}

// currentPlan is the plan being built. Image hooks get only their node,
// and proxies need the nodes they point at. Build is single-threaded.
var currentPlan *plan.Plan

// UsePlan sets the plan that image hooks may look at.
func UsePlan(p *plan.Plan) { currentPlan = p }

func pgbouncerImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	repo, err := pgToolsRepo(pgMajorOr(planPG(currentPlan, c.Nodes)), o)
	if err != nil {
		return images.Install{}, err
	}
	pkgs, repos := toolInstall(c, "percona-pgbouncer")
	return images.Install{Repo: repo, Repos: repos, Packages: pkgs,
		Post: []string{"for u in pgbouncer percona-pgbouncer.socket percona-pgbouncer; do systemctl disable $u 2>/dev/null || true; done"}}, nil
}

func pgHAProxyImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	repo, err := pgToolsRepo(pgMajorOr(planPG(currentPlan, c.Nodes)), o)
	if err != nil {
		return images.Install{}, err
	}
	return images.Install{Repo: repo, Packages: []string{"percona-haproxy"},
		Post: []string{"systemctl disable haproxy 2>/dev/null || true"}}, nil
}

// readySteps returns the steps after which a node serves PostgreSQL (or
// proxies it).
func readySteps(x *Ctx, name string) []string {
	n := x.Node(name)
	if n == nil {
		return nil
	}
	var out []string
	for _, c := range n.Components {
		switch {
		case isPostgres(c.Keyword):
			if hasKeyword(n, "patroni") {
				out = append(out, StepID(name, "patroni", "start"))
			} else {
				out = append(out, StepID(name, c.Keyword, "configure"))
			}
		case c.Keyword == "haproxy-patroni" || c.Keyword == "haproxy-pg" || c.Keyword == "pgbouncer":
			out = append(out, StepID(name, c.Keyword, "configure"))
		}
	}
	return out
}

func pgbouncerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	if len(c.Nodes) == 0 {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("pgbouncer needs a node, for example pgbouncer:node0") }})
		return
	}
	target := c.Nodes[0]
	pg := planPG(x.Plan, c.Nodes)
	pass := pgPassword(pg)
	if v := c.Get("password"); v != "" {
		pass = v
	}
	deps := append([]string{BootStep(n.Name)}, readySteps(x, target)...)
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`mkdir -p /etc/pgbouncer /var/log/pgbouncer /var/run/pgbouncer
u=pgbouncer; getent passwd pgbouncer >/dev/null || u=postgres
cat > /etc/pgbouncer/pgbouncer.ini <<'DBLAUNCH_INI'
[databases]
* = host=%[1]s port=5432

[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432
auth_type = md5
auth_file = /etc/pgbouncer/userlist.txt
pool_mode = transaction
max_client_conn = 100
default_pool_size = 20
logfile = /var/log/pgbouncer/pgbouncer.log
pidfile = /var/run/pgbouncer/pgbouncer.pid
admin_users = postgres
DBLAUNCH_INI
printf '"postgres" "%%s"\n' %[2]s > /etc/pgbouncer/userlist.txt
chown -R $u: /etc/pgbouncer /var/log/pgbouncer /var/run/pgbouncer; chmod 640 /etc/pgbouncer/userlist.txt
# Percona's Debian and Ubuntu package names its unit percona-pgbouncer.
svc=pgbouncer; systemctl cat pgbouncer.service >/dev/null 2>&1 || svc=percona-pgbouncer
systemctl enable "$svc" >/dev/null 2>&1; systemctl restart "$svc" || { journalctl -u "$svc" --no-pager | tail -15; exit 1; }
for i in $(seq 1 100); do (exec 3<>/dev/tcp/127.0.0.1/6432) 2>/dev/null && exit 0; sleep 0.1; done
echo "pgbouncer does not listen on 6432"; exit 1
`, target, shellQuote(strings.ReplaceAll(pass, `"`, `""`)))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if from := pgClientNode(x, n.Name); from != "" {
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{configure}, Timeout: time.Minute,
			Run: func(ctx context.Context) error { return pgQueryThrough(ctx, x, from, n.Name, "6432", pass, "") },
		})
	}
}

// pgClientNode returns a node with psql, other than the proxy itself if
// possible, to test a proxy from.
func pgClientNode(x *Ctx, except string) string {
	for _, n := range x.Plan.Nodes {
		if n.Name != except && componentOf(n, isPostgres) != nil {
			return n.Name
		}
	}
	return ""
}

// pgQueryThrough connects from node from to host:port and, when want is
// set, checks pg_is_in_recovery() returns it ("f" or "t").
func pgQueryThrough(ctx context.Context, x *Ctx, from, host, port, pass, want string) error {
	n := x.Node(from)
	pg := componentOf(n, isPostgres)
	if pg == nil {
		return fmt.Errorf("%s has no psql to test with", from)
	}
	return waitFor(ctx, 45*time.Second, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, from, pgEnv(pgMajor(pg))+fmt.Sprintf(
			"PGPASSWORD=%s PGCONNECT_TIMEOUT=3 $BIN/psql -X -h %s -p %s -U postgres -d postgres -tAc 'SELECT pg_is_in_recovery()' 2>&1 || true",
			shellQuote(pass), host, port))
		if err != nil {
			return false, "", err
		}
		got := strings.TrimSpace(out)
		if (want == "" && (got == "t" || got == "f")) || got == want {
			return true, "", nil
		}
		return false, fmt.Sprintf("through %s:%s: %s", host, port, got), nil
	})
}

func pgbouncerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	from := pgClientNode(x, n.Name)
	if from == "" {
		return nil
	}
	pass := pgPassword(planPG(x.Plan, c.Nodes))
	return []Check{{Name: "a query through pgbouncer on 6432 works", Run: func(ctx context.Context) error {
		return pgQueryThrough(ctx, x, from, n.Name, "6432", pass, "")
	}}}
}

// pgHAProxyBackend reports whether a haproxy-pg lists the node.
func pgHAProxyBackend(x *Ctx, name string) bool {
	for _, o := range x.Plan.Nodes {
		for _, c := range o.Components {
			if c.Keyword != "haproxy-pg" {
				continue
			}
			for _, m := range c.Nodes {
				if m == name {
					return true
				}
			}
		}
	}
	return false
}

// pgClustercheck reports whether pgSteps runs clustercheck on the node:
// asked for, or needed by a haproxy-pg. Patroni has its own REST checks.
func pgClustercheck(x *Ctx, n *plan.Node, c *plan.Component) bool {
	if hasKeyword(n, "patroni") || c.Get("start-db") == "0" {
		return false
	}
	return c.Has("clustercheck") || pgHAProxyBackend(x, n.Name)
}

// pgHAProxyCheckPort returns the port HAProxy checks a backend on:
// Patroni's REST API, or clustercheck.
func pgHAProxyCheckPort(x *Ctx, c *plan.Component, name string) string {
	if c.Keyword == "haproxy-patroni" || hasKeyword(x.Node(name), "patroni") {
		return "8008"
	}
	return "9200"
}

// pgHAProxyConfig routes 5432 to the server that answers 200 to
// GET /primary and 5433 to those that answer 200 to GET /replica: both
// Patroni and dbLaunch's clustercheck answer these.
func pgHAProxyConfig(x *Ctx, c *plan.Component) string {
	var b strings.Builder
	b.WriteString(`global
    maxconn 100
defaults
    log global
    mode tcp
    retries 2
    timeout client 30m
    timeout connect 4s
    timeout server 30m
    timeout check 5s
listen stats
    mode http
    bind *:8404
    stats enable
    stats uri /stats
`)
	for _, l := range []struct{ name, bind, check string }{
		{"pgReadWrite", "5432", "GET /primary"}, {"pgReadOnly", "5433", "GET /replica"},
	} {
		fmt.Fprintf(&b, "listen %s\n    bind *:%s\n    option httpchk %s\n", l.name, l.bind, l.check)
		b.WriteString("    http-check expect status 200\n    default-server inter 3s fall 3 rise 2 on-marked-down shutdown-sessions\n")
		for _, n := range c.Nodes {
			fmt.Fprintf(&b, "    server %s %s:5432 maxconn 100 check port %s\n", n, n, pgHAProxyCheckPort(x, c, n))
		}
	}
	return b.String()
}

func pgHAProxySteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	deps := []string{BootStep(n.Name)}
	for _, m := range c.Nodes {
		deps = append(deps, readySteps(x, m)...)
		if c.Keyword == "haproxy-pg" {
			if pg := componentOf(x.Node(m), isPostgres); pg != nil && pgClustercheck(x, x.Node(m), pg) {
				deps = append(deps, StepID(m, pg.Keyword, "clustercheck"))
			}
		}
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`cat > /etc/haproxy/haproxy.cfg <<'DBLAUNCH_HAPROXY'
%s
DBLAUNCH_HAPROXY
haproxy -c -f /etc/haproxy/haproxy.cfg >/dev/null || haproxy -c -f /etc/haproxy/haproxy.cfg
systemctl enable haproxy >/dev/null 2>&1; systemctl restart haproxy || { journalctl -u haproxy --no-pager | tail -15; exit 1; }
`, pgHAProxyConfig(x, c))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	from := pgClientNode(x, n.Name)
	if from == "" {
		return
	}
	pass := pgPassword(planPG(x.Plan, c.Nodes))
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{configure}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error { return pgHAProxyVerify(ctx, x, from, n.Name, pass, len(c.Nodes) > 1) },
	})
}

// pgHAProxyVerify proves 5432 reaches the primary and, with replicas,
// 5433 reaches a replica.
func pgHAProxyVerify(ctx context.Context, x *Ctx, from, host, pass string, replicas bool) error {
	if err := pgQueryThrough(ctx, x, from, host, "5432", pass, "f"); err != nil {
		return err
	}
	if replicas {
		return pgQueryThrough(ctx, x, from, host, "5433", pass, "t")
	}
	return nil
}

func pgHAProxyChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	from := pgClientNode(x, n.Name)
	if from == "" {
		return nil
	}
	pass := pgPassword(planPG(x.Plan, c.Nodes))
	return []Check{{Name: "5432 reaches the primary and 5433 a replica", Run: func(ctx context.Context) error {
		return pgHAProxyVerify(ctx, x, from, n.Name, pass, len(c.Nodes) > 1)
	}}}
}

// pgClustercheckSteps adds the clustercheck service of pg/ppg,clustercheck:
// HTTP on 9200 answers 200 on a primary, 206 on a standby and 503 when the
// server does not answer. GET /primary and GET /replica answer as
// Patroni's REST API does: 200 when the server has that role, 503 when
// not. A systemd socket runs one check per connection.
func pgClustercheckSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component, after string) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "clustercheck"), Node: n.Name, Deps: []string{after}, Timeout: time.Minute,
		Run: func(ctx context.Context) error {
			script := pgEnv(pgMajor(c)) + `cat > /usr/local/bin/pgsqlchk <<DBLAUNCH_CHK
#!/bin/bash
# Read the request first: closing with unread data resets the connection.
req=; IFS= read -r -t 2 req || true; req=\${req%\$'\r'}
if [ -n "\$req" ]; then
  while IFS= read -r -t 2 line; do line=\${line%\$'\r'}; [ -z "\$line" ] && break; done
fi
set -- \$req; path=\${2:-/}
r=\$(cd /tmp && runuser -u postgres -- $BIN/psql -X -h /var/run/postgresql -tAc 'SELECT pg_is_in_recovery()' 2>/dev/null)
case "\$r" in f) body=primary ;; t) body=standby ;; *) body=down ;; esac
case "\$path:\$body" in
  /primary:primary|/replica:standby) code="200 OK" ;;
  /primary:*|/replica:*) code="503 Service Unavailable" ;;
  *:primary) code="200 OK" ;;
  *:standby) code="206 Partial Content" ;;
  *) code="503 Service Unavailable" ;;
esac
printf 'HTTP/1.1 %s\r\nContent-Type: text/plain\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s' "\$code" "\${#body}" "\$body"
DBLAUNCH_CHK
chmod 755 /usr/local/bin/pgsqlchk
cat > /etc/systemd/system/pgsqlchk.socket <<'DBLAUNCH_UNIT'
[Unit]
Description=PostgreSQL clustercheck (dblaunch)
[Socket]
ListenStream=9200
Accept=yes
[Install]
WantedBy=sockets.target
DBLAUNCH_UNIT
cat > /etc/systemd/system/pgsqlchk@.service <<'DBLAUNCH_UNIT'
[Unit]
Description=PostgreSQL clustercheck
[Service]
ExecStart=/usr/local/bin/pgsqlchk
StandardInput=socket
StandardOutput=socket
DBLAUNCH_UNIT
systemctl daemon-reload
systemctl enable --now pgsqlchk.socket >/dev/null 2>&1
`
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

package recipes

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// PMM. The server always runs from its image, with the admin password of
// every other dblaunch login. pmm-client:server=nodeN[:port] registers
// the node with that server and adds the database the node runs: MySQL
// family (Performance Schema query source), PostgreSQL (pg_stat_statements)
// or MongoDB, as anydbver does.
func init() {
	registerFast("pmm-server", FastRecipe{Image: "percona/pmm-server", DefaultTag: "3",
		Run: pmmServerRun, Steps: pmmServerSteps, Checks: pmmServerChecks})
	register("pmm-client", Recipe{Image: pmmClientImage, Steps: pmmClientSteps, Checks: pmmClientChecks})
}

// pmmMajor returns the PMM major a version or tag belongs to.
func pmmMajor(v string) string {
	switch {
	case strings.HasPrefix(v, "1."), v == "1":
		return "1"
	case strings.HasPrefix(v, "2."), v == "2":
		return "2"
	}
	return "3"
}

func pmmServerTag(c *plan.Component) string {
	if c.Image != "" && c.Image != "true" {
		if i := strings.LastIndex(c.Image, ":"); i > 0 {
			return c.Image[i+1:]
		}
	}
	return c.Spec
}

// pmmServerPort is the HTTPS port inside the server container.
func pmmServerPort(c *plan.Component) string {
	if pmmMajor(pmmServerTag(c)) == "3" {
		return "8443"
	}
	return "443"
}

func pmmServerRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	inner := pmmServerPort(c)
	env = []string{"PMM_ADMIN_PASSWORD=" + c.Get("password"), "GF_SECURITY_DISABLE_BRUTE_FORCE_LOGIN_PROTECTION=true"}
	switch p := c.Get("port"); {
	case p == "":
		args = []string{"-p", inner}
	case strings.Contains(p, ":"):
		args = []string{"-p", p}
	default:
		args = []string{"-p", p + ":" + inner}
	}
	return env, args, nil
}

func pmmServerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	inner := pmmServerPort(c)
	pass := c.Get("password")
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 6 * time.Minute,
		Run: func(ctx context.Context) error {
			script := fmt.Sprintf(`ok=0
for i in $(seq 1 1500); do
  curl -skf https://127.0.0.1:%[1]s/v1/server/readyz >/dev/null 2>&1 && { ok=1; break; }
  curl -skf https://127.0.0.1:%[1]s/v1/readyz >/dev/null 2>&1 && { ok=1; break; }
  sleep 0.2
done
[ $ok = 1 ] || { echo "PMM Server was not ready after 5 minutes"; exit 1; }
for i in $(seq 1 60); do
  curl -skf -u admin:%[2]s https://127.0.0.1:%[1]s/graph/api/user >/dev/null 2>&1 && exit 0
  change-admin-password %[3]s >/dev/null 2>&1 || grafana cli --homepath /usr/share/grafana admin reset-admin-password %[3]s >/dev/null 2>&1 || true
  sleep 1
done
echo "the admin login did not work"; exit 1
`, inner, shellQuote(pass), shellQuote(pass))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func pmmServerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	inner := pmmServerPort(c)
	return []Check{{Name: "admin logs in to PMM Server", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf("curl -skf -u admin:%s https://127.0.0.1:%s/graph/api/user >/dev/null",
			shellQuote(c.Get("password")), inner))
		return err
	}}}
}

func pmmClientImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	return images.Install{Repo: r.Repo, Packages: r.Packages,
		Post: []string{"systemctl disable pmm-agent 2>/dev/null || true"}}, nil
}

// pmmTarget resolves server=nodeN[:port] to the server's node, host,
// port and password.
func pmmTarget(x *Ctx, v string) (node, hostport, pass string, err error) {
	host, port, _ := strings.Cut(v, ":")
	srv := componentOf(x.Node(host), func(kw string) bool { return kw == "pmm-server" })
	if srv == nil {
		return "", "", "", fmt.Errorf("server=%s: %s runs no pmm-server", v, host)
	}
	if port == "" {
		port = pmmServerPort(srv)
	}
	return host, host + ":" + port, srv.Get("password"), nil
}

// pmmServiceSteps returns the steps a node's database is ready after,
// and the pmm-admin add command for it.
func pmmService(x *Ctx, n *plan.Node, pass string) (deps []string, add string) {
	for _, c := range n.Components {
		switch {
		case isMySQLFamily(c.Keyword) || isPXC(c.Keyword) || isMariaDB(c.Keyword):
			deps = append(deps, StepID(n.Name, c.Keyword, "configure"))
			add = fmt.Sprintf("pmm-admin add mysql --query-source=perfschema --username=root --password=%s --service-name=%s-mysql --host=127.0.0.1 --port=3306",
				shellQuote(c.Get("password")), n.Name)
		case isPostgres(c.Keyword):
			step := StepID(n.Name, c.Keyword, "configure")
			if hasKeyword(n, "patroni") {
				step = StepID(n.Name, "patroni", "start")
			}
			deps = append(deps, step)
			add = fmt.Sprintf("pmm-admin add postgresql --username=postgres --password=%s --service-name=%s-postgresql --host=127.0.0.1 --port=5432",
				shellQuote(c.Get("password")), n.Name)
			if cl := c.Get("cluster"); cl != "" && hasKeyword(n, "patroni") {
				add += " --cluster=" + shellQuote(cl)
			}
		case isMongo(c.Keyword):
			if c.Get("start-db") == "0" {
				continue
			}
			step := StepID(n.Name, c.Keyword, "initiate")
			switch {
			case hasKeyword(n, "mongos-cfg"):
				step = StepID(n.Name, "mongos", "start") // mongos, no mongod
			case c.Get("replica-set") != "" && c.Get("master") != "":
				step = StepID(n.Name, c.Keyword, "join")
			}
			deps = append(deps, step)
			add = fmt.Sprintf("pmm-admin add mongodb --username=%s --password=%s --service-name=%s-mongodb --host=127.0.0.1 --port=27017",
				shellQuote(c.Get("user")), shellQuote(c.Get("password")), n.Name)
			if rs := c.Get("replica-set"); rs != "" {
				add += " --replication-set=" + shellQuote(rs) + " --cluster=" + shellQuote(rs)
			}
		}
	}
	return deps, add
}

func pmmClientSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	srvNode, hostport, pass, err := pmmTarget(x, c.Get("server"))
	if err != nil || c.Get("server") == "" {
		if err == nil {
			return // installed only
		}
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return err }})
		return
	}
	deps, add := pmmService(x, n, pass)
	deps = append(deps, BootStep(n.Name), StepID(srvNode, "pmm-server", "configure"))
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			u := fmt.Sprintf("https://admin:%s@%s", url.QueryEscape(pass), hostport)
			script := fmt.Sprintf(`systemctl enable --now pmm-agent >/dev/null 2>&1 || true
ok=0
for i in $(seq 1 10); do
  out=$(pmm-admin config --server-insecure-tls --server-url=%s --force 2>&1) && { ok=1; break; }
  echo "$out" | grep -q 'already exists' && { ok=1; break; }
  sleep 2
done
[ $ok = 1 ] || { echo "$out" | tail -5; exit 1; }
`, shellQuote(u))
			if add != "" {
				script += fmt.Sprintf(`for i in $(seq 1 10); do out=$(%s 2>&1) && break; echo "$out" | grep -q 'already exists' && break; sleep 2; done
pmm-admin list | grep -q %s || { echo "$out" | tail -5; exit 1; }
`, add, shellQuote(n.Name+"-"))
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
}

func pmmClientChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if c.Get("server") == "" {
		return []Check{{Name: "pmm-admin is installed", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "pmm-admin --version >/dev/null")
			return err
		}}}
	}
	srvNode, hostport, pass, err := pmmTarget(x, c.Get("server"))
	return []Check{{Name: "PMM Server on " + srvNode + " lists " + n.Name + "'s services", Run: func(ctx context.Context) error {
		if err != nil {
			return err
		}
		_, add := pmmService(x, n, pass)
		want := n.Name
		if add != "" {
			want = n.Name + "-"
		}
		// Ask the server, not the agent: the service is registered there.
		_, err := x.Exec(ctx, n.Name, fmt.Sprintf(`for i in $(seq 1 30); do
  out=$(curl -skf -u admin:%[1]s https://%[2]s/v1/inventory/services 2>/dev/null || curl -skf -u admin:%[1]s -X POST https://%[2]s/v1/inventory/Services/List 2>/dev/null)
  echo "$out" | grep -q %[3]s && exit 0
  sleep 1
done
echo "the server does not list %[4]s"; exit 1
`, shellQuote(pass), hostport, shellQuote(want), n.Name))
		return err
	}}}
}

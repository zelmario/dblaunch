package recipes

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/node"
	"github.com/zelmario/dblaunch/internal/plan"
)

// pmm-client from its image (docker-image or --fast). Two shapes:
//
//   - Next to a database image on the same node (--fast ps:8.4
//     pmm-client:server=node0:8443): a sidecar container shares the
//     database container's network, registers the node with PMM Server and
//     adds the database at 127.0.0.1.
//   - Alone on its node with mysql=nodeM (anydbver's form): the client
//     container registers itself and adds the MySQL server on nodeM
//     remotely.
//
// Unlike anydbver, the server address keeps its port, so PMM 3 (8443)
// works, and PostgreSQL and MongoDB images are added too.
func init() {
	registerFast("pmm-client", FastRecipe{Image: "percona/pmm-client", DefaultTag: "3", Companion: true,
		Tag: pmmClientTag, Run: pmmFastRun, StartAfter: pmmFastStartAfter,
		Steps: pmmFastSteps, Checks: pmmFastChecks})
}

var pmmBuildSuffix = regexp.MustCompile(`^(\d+\.\d+\.\d+)-\d+$`)

// pmmClientTag strips the package build from a version: 3.7.0-7 -> 3.7.0.
func pmmClientTag(spec string) string {
	if m := pmmBuildSuffix.FindStringSubmatch(spec); m != nil {
		return m[1]
	}
	return spec
}

// pmmFastMain reports whether pmm-client is the node's own image, not a
// sidecar of a database image.
func pmmFastMain(n *plan.Node, c *plan.Component) bool {
	for _, o := range n.Components {
		if o == c {
			continue
		}
		if r, ok := fastRegistry[o.Keyword]; ok && !r.Companion {
			return false
		}
	}
	return true
}

// pmmFastEnv is the environment that makes the image's entrypoint
// register with PMM Server and run pmm-agent.
func pmmFastEnv(nodeName, hostport, pass string) []string {
	return []string{
		"PMM_AGENT_SERVER_ADDRESS=" + hostport,
		"PMM_AGENT_SERVER_USERNAME=admin",
		"PMM_AGENT_SERVER_PASSWORD=" + pass,
		"PMM_AGENT_SERVER_INSECURE_TLS=1",
		"PMM_AGENT_SETUP=1",
		"PMM_AGENT_SETUP_FORCE=1",
		"PMM_AGENT_SETUP_NODE_NAME=" + nodeName,
		"PMM_AGENT_CONFIG_FILE=config/pmm-agent.yaml",
	}
}

func pmmFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	_, hostport, pass, err := pmmTarget(x, c.Get("server"))
	if err != nil {
		return nil, nil, nil // the configure step reports the error
	}
	return pmmFastEnv(n.Name, hostport, pass), nil, nil
}

func pmmFastStartAfter(x *Ctx, n *plan.Node, c *plan.Component) []string {
	if srv, _, _, err := pmmTarget(x, c.Get("server")); err == nil {
		// The entrypoint registers once, at start.
		return []string{StepID(srv, "pmm-server", "configure")}
	}
	return nil
}

// pmmFastService returns the pmm-admin add command for the database
// image on node db, reached at host, and the step it is ready after.
func pmmFastService(x *Ctx, db, host string) (add, ready string, err error) {
	dn := x.Node(db)
	if dn == nil {
		return "", "", fmt.Errorf("no node %s", db)
	}
	for _, c := range dn.Components {
		ready = StepID(db, c.Keyword, "configure")
		pw := shellQuote(c.Get("password"))
		switch {
		case isMySQLFamily(c.Keyword) || isPXC(c.Keyword) || isMariaDB(c.Keyword):
			return fmt.Sprintf("pmm-admin add mysql --query-source=perfschema --username=root --password=%s --host=%s --port=3306 --service-name=%s-mysql", pw, host, db), ready, nil
		case isPostgres(c.Keyword):
			// The image does not preload pg_stat_statements.
			return fmt.Sprintf("pmm-admin add postgresql --query-source=none --username=postgres --password=%s --host=%s --port=5432 --service-name=%s-postgresql", pw, host, db), ready, nil
		case isMongo(c.Keyword):
			add = fmt.Sprintf("pmm-admin add mongodb --username=%s --password=%s --host=%s --port=27017 --service-name=%s-mongodb",
				shellQuote(c.Get("user")), pw, host, db)
			if rs := c.Get("replica-set"); rs != "" {
				add += " --replication-set=" + shellQuote(rs) + " --cluster=" + shellQuote(rs)
			}
			return add, ready, nil
		}
	}
	return "", "", fmt.Errorf("%s runs no database pmm-client can add (MySQL family, PostgreSQL, MongoDB)", db)
}

// pmmFastContainer is the container pmm-admin runs in.
func pmmFastContainer(x *Ctx, n *plan.Node, c *plan.Component) string {
	if pmmFastMain(n, c) {
		return x.Container(n.Name)
	}
	return x.Container(n.Name) + "-pmm-client"
}

func pmmFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	srv, hostport, pass, err := pmmTarget(x, c.Get("server"))
	main := pmmFastMain(n, c)
	db, host := n.Name, "127.0.0.1"
	if main {
		db, host = c.Get("mysql"), c.Get("mysql")
	}
	var add, ready string
	if err == nil && db != "" {
		add, ready, err = pmmFastService(x, db, host)
		if p := c.Get("port"); err == nil && main && p != "" {
			// port= is the MySQL port of mysql=nodeN (a proxy, a second
			// instance) when it is not 3306.
			add = strings.Replace(add, "--port=3306", "--port="+p, 1)
		}
	}
	if err == nil && c.Get("server") == "" {
		err = fmt.Errorf("pmm-client from an image needs server=nodeN")
	}
	if err != nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return err }})
		return
	}
	deps := []string{BootStep(n.Name), StepID(srv, "pmm-server", "configure")}
	if ready != "" {
		deps = append(deps, ready)
	}
	ctr := pmmFastContainer(x, n, c)
	ref := ImageRef(fastRegistry[c.Keyword], c, "")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 10 * time.Minute,
		Run: func(ctx context.Context) error {
			if !main {
				if err := pullMissing(ctx, ref); err != nil {
					return err
				}
				_, _ = docker.Run(ctx, "rm", "-f", "-v", ctr)
				a := []string{"run", "-d", "--name", ctr, "--network", "container:" + x.Container(n.Name)}
				for k, v := range x.Scope.Labels(n.Name+"-pmm-client", plan.ProviderImage, "") {
					a = append(a, "--label", k+"="+v)
				}
				for _, e := range pmmFastEnv(n.Name, hostport, pass) {
					a = append(a, "-e", e)
				}
				if _, err := docker.Run(ctx, append(a, ref)...); err != nil {
					return err
				}
			}
			if err := pmmFastConnect(ctx, ctr, hostport); err != nil {
				return err
			}
			script := ""
			if add != "" {
				script += fmt.Sprintf(`ok=0
for i in $(seq 1 60); do
  out=$(timeout 60 %s 2>&1) && { ok=1; break; }
  echo "$out" | grep -q 'already exists' && { ok=1; break; }
  sleep 2
done
[ $ok = 1 ] || { echo "$out" | tail -5; exit 1; }
`, add)
			}
			if script == "" {
				return nil
			}
			_, err := node.Exec(ctx, ctr, script)
			return err
		},
	})
}

// pmmFastConnect waits until the client container's pmm-agent is
// connected. The image registers once at start, and PMM Server sometimes
// answers concurrent registrations with an internal error: the container
// then exits, and starting it again registers again.
func pmmFastConnect(ctx context.Context, ctr, hostport string) error {
	var last string
	for attempt := 0; attempt < 6; attempt++ {
		st, err := docker.Run(ctx, "inspect", "-f", "{{.State.Running}}", ctr)
		if err != nil {
			return err
		}
		if strings.TrimSpace(st) != "true" {
			if _, err := docker.Run(ctx, "start", ctr); err != nil {
				return err
			}
		}
		out, err := node.Exec(ctx, ctr, `for i in $(seq 1 120); do
  pmm-admin status 2>/dev/null | grep -q 'Connected *: *true' && exit 0
  sleep 0.5
done
pmm-admin status 2>&1 | tail -5; exit 1`)
		if err == nil {
			return nil
		}
		last = strings.TrimSpace(out)
		if l, _ := docker.Run(ctx, "logs", "--tail", "3", ctr); l != "" {
			last = strings.TrimSpace(l)
		}
		time.Sleep(time.Duration(attempt+1) * time.Second)
	}
	return fmt.Errorf("pmm-agent in %s did not connect to %s: %s", ctr, hostport, last)
}

func pmmFastChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	srv, hostport, pass, err := pmmTarget(x, c.Get("server"))
	// What the server must list: the services added, or the node itself.
	api, field, want := "services", "service_name", n.Name+"-"
	if pmmFastMain(n, c) {
		if m := c.Get("mysql"); m != "" {
			want = m + "-mysql"
		} else {
			api, field, want = "nodes", "node_name", n.Name
		}
	}
	ctr := pmmFastContainer(x, n, c)
	return []Check{{Name: "PMM Server on " + srv + " lists " + strings.TrimSuffix(want, "-"), Timeout: 5 * time.Minute, Run: func(ctx context.Context) error {
		if err != nil {
			return err
		}
		_, err := node.Exec(ctx, ctr, fmt.Sprintf(`end=$((SECONDS + 280))
while [ $SECONDS -lt $end ]; do
  out=$(curl -m 20 -skf -u admin:%[1]s https://%[2]s/v1/inventory/%[5]s 2>/dev/null || curl -m 20 -skf -u admin:%[1]s -X POST https://%[2]s/v1/inventory/%[6]s/List 2>/dev/null) || true
  echo "$out" | grep -Eq %[3]s && exit 0
  sleep 2
done
echo "the server does not list %[4]s"; exit 1
`, shellQuote(pass), hostport, shellQuote(`"`+field+`": ?"`+regexp.QuoteMeta(want)), want, api, strings.ToUpper(api[:1])+api[1:]))
		return err
	}}}
}

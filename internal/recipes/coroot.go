package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Coroot, as in anydbver. coroot-server runs Coroot from its image, with
// ClickHouse, Prometheus and the cluster agent as sidecar containers of
// the same node, and a node agent that watches this namespace's
// containers (eBPF, host PID namespace). UI login admin / admin.
// coroot-client:server=nodeN makes the node's database known to Coroot:
// dblaunch waits until Coroot lists the node's application, then gives
// Coroot the database credentials. Unlike anydbver, a client failure
// fails the deploy instead of being logged and skipped.
func init() {
	registerFast("coroot-server", FastRecipe{Image: "ghcr.io/coroot/coroot", Run: corootRun,
		StartAfter: corootStartAfter, Steps: corootServerSteps, Checks: corootServerChecks})
	register("coroot-client", Recipe{Steps: corootClientSteps, Checks: corootClientChecks})
	registerFast("coroot-client", FastRecipe{Companion: true, Steps: corootClientSteps, Checks: corootClientChecks})
}

const (
	corootAdmin    = "admin"
	corootPassword = keywords.DefaultPassword
	corootCH       = "clickhouse/clickhouse-server:24.3"
	corootProm     = "prom/prometheus:v2.53.5"
	corootCluster  = "ghcr.io/coroot/coroot-cluster-agent"
	corootNode     = "ghcr.io/coroot/coroot-node-agent"
)

// corootSidecar names a sidecar of the server node: node0-prometheus.
func corootSidecar(n, part string) string { return n + "-" + part }

func corootRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	env = []string{"AUTH_BOOTSTRAP_ADMIN_PASSWORD=" + corootPassword}
	args = []string{"-u", "root"}
	switch p := c.Get("port"); {
	case p == "":
		args = append(args, "-p", "8080")
	case strings.Contains(p, ":"):
		args = append(args, "-p", p)
	default:
		args = append(args, "-p", p+":8080")
	}
	cmd = []string{"--data-dir=/data",
		"--bootstrap-prometheus-url=http://" + corootSidecar(n.Name, "prometheus") + ":9090",
		"--bootstrap-refresh-interval=15s",
		"--bootstrap-clickhouse-address=" + corootSidecar(n.Name, "clickhouse") + ":9000"}
	return env, args, cmd
}

func corootStartAfter(x *Ctx, n *plan.Node, c *plan.Component) []string {
	return []string{StepID(n.Name, c.Keyword, "sidecars")}
}

// runSidecar starts a helper container of a node on the namespace network.
// Its labels make destroy remove it with the namespace.
func runSidecar(ctx context.Context, x *Ctx, n, part, image string, args, cmd []string) error {
	name := x.Container(n) + "-" + part
	_, _ = docker.Run(ctx, "rm", "-f", "-v", name)
	a := []string{"run", "-d", "--name", name, "--network", x.Scope.Network(), "--network-alias", corootSidecar(n, part)}
	for k, v := range x.Scope.Labels(corootSidecar(n, part), plan.ProviderImage, "") {
		a = append(a, "--label", k+"="+v)
	}
	a = append(a, args...)
	a = append(a, image)
	a = append(a, cmd...)
	_, err := docker.Run(ctx, a...)
	return err
}

func pullMissing(ctx context.Context, refs ...string) error {
	errs := make(chan error, len(refs))
	for _, r := range refs {
		go func(r string) {
			if images.Exists(ctx, r) {
				errs <- nil
				return
			}
			_, err := docker.Run(ctx, "pull", "-q", r)
			errs <- err
		}(r)
	}
	for range refs {
		if err := <-errs; err != nil {
			return err
		}
	}
	return nil
}

func corootServerSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "sidecars"), Node: n.Name, Deps: []string{"namespace/network"}, Timeout: 15 * time.Minute,
		Run: func(ctx context.Context) error {
			if err := pullMissing(ctx, corootCH, corootProm, corootCluster, corootNode); err != nil {
				return err
			}
			if err := runSidecar(ctx, x, n.Name, "clickhouse", corootCH,
				[]string{"-e", "CLICKHOUSE_SKIP_USER_SETUP=1", "--ulimit", "nofile=262144:262144"}, nil); err != nil {
				return err
			}
			return runSidecar(ctx, x, n.Name, "prometheus", corootProm, nil,
				[]string{"--config.file=/etc/prometheus/prometheus.yml", "--storage.tsdb.path=/prometheus",
					"--web.enable-remote-write-receiver"})
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			if _, err := x.Exec(ctx, n.Name, corootLogin+`echo ok`); err != nil {
				return err
			}
			coroot := "http://" + n.Name + ":8080"
			if err := runSidecar(ctx, x, n.Name, "cluster-agent", corootCluster, nil,
				[]string{"--coroot-url=" + coroot, "--metrics-scrape-interval=15s", "--config-update-interval=15s",
					"--metrics-wal-dir=/tmp"}); err != nil {
				return err
			}
			// The node agent sees every process on the host; the allowlist
			// keeps it to this namespace's containers.
			return runSidecar(ctx, x, n.Name, "node-agent", corootNode,
				[]string{"--privileged", "--pid", "host", "--init",
					"-v", "/sys/kernel/tracing:/sys/kernel/tracing", "-v", "/sys/kernel/debug:/sys/kernel/debug",
					"-v", "/sys/fs/cgroup:/host/sys/fs/cgroup:ro"},
				[]string{"--collector-endpoint=" + coroot, "--cgroupfs-root=/host/sys/fs/cgroup",
					"--container-allowlist=^/docker/" + x.Container("") + "",
					"--wal-dir=/tmp"})
		},
	})
}

// corootLogin waits for Coroot and logs in as admin; later commands use
// the cookie jar and $P, the first project's id.
const corootLogin = `C=http://127.0.0.1:8080; J=/tmp/dblaunch-coroot.jar
for i in $(seq 1 600); do curl -m 15 -sf $C/health >/dev/null 2>&1 && break; sleep 0.2; done
ok=0
for i in $(seq 1 120); do
  curl -m 15 -sf -c $J -H 'Content-Type: application/json' -d '{"email":"` + corootAdmin + `","password":"` + corootPassword + `"}' $C/api/login >/dev/null 2>&1 && { ok=1; break; }
  sleep 0.5
done
[ $ok = 1 ] || { echo "cannot log in to Coroot as admin"; exit 1; }
P=""
for i in $(seq 1 120); do
  P=$(curl -m 15 -sf -b $J $C/api/user | grep -o '"projects":\[{"id":"[^"]*"' | sed 's/.*"id":"//; s/"$//') || true
  [ -n "$P" ] && break; sleep 0.5
done
[ -n "$P" ] || { echo "Coroot has no project"; exit 1; }
`

func corootServerChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	return []Check{{Name: "admin logs in to Coroot and the project exists", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, corootLogin+"echo ok")
		return err
	}}}
}

// corootTarget is what Coroot needs to monitor a node's database.
type corootTarget struct {
	Comp       *plan.Component
	Type, Port string
	User, Pass string
}

func corootTargetOf(n *plan.Node, client *plan.Component) (*corootTarget, error) {
	var t *corootTarget
	for _, c := range n.Components {
		switch {
		case isMySQLFamily(c.Keyword) || isPXC(c.Keyword) || isMariaDB(c.Keyword):
			t = &corootTarget{Comp: c, Type: "mysql", Port: "3306", User: "root", Pass: c.Get("password")}
		case isPostgres(c.Keyword):
			t = &corootTarget{Comp: c, Type: "postgres", Port: "5432", User: "postgres", Pass: c.Get("password")}
		case isMongo(c.Keyword):
			t = &corootTarget{Comp: c, Type: "mongodb", Port: "27017", User: c.Get("user"), Pass: c.Get("password")}
			if n.Provider == plan.ProviderImage {
				t.User = "admin" // the image's root user
			}
		case c.Keyword == "valkey":
			t = &corootTarget{Comp: c, Type: "redis", Port: "6379", Pass: c.Get("password")}
		}
		if t != nil {
			break
		}
	}
	if t == nil {
		return nil, fmt.Errorf("coroot-client: %s runs no database Coroot can monitor (MySQL family, PostgreSQL, MongoDB, Valkey)", n.Name)
	}
	if v := client.Get("user"); v != "" {
		t.User = v
	}
	if v := client.Get("password"); v != "" {
		t.Pass = v
	}
	if v := client.Get("port"); v != "" {
		t.Port = v
	}
	return t, nil
}

// corootApp waits until Coroot lists the node's container as an
// application; $A is its id afterwards.
func corootApp(container string) string {
	// A new Coroot fills its cache with the last hour first and lists no
	// application until then: on a busy laptop the "cache lag" went from
	// 56 to 18 minutes in two minutes and took longer than 4 in all. The
	// wait goes on while Coroot says it is synchronizing, up to 14 minutes.
	return corootLogin + fmt.Sprintf(`A="$P:_:Unknown:%[1]s"
end=$((SECONDS + 240)); cap=$((SECONDS + 840))
while :; do
  r=$(curl -m 15 -s -b $J "$C/api/project/$P/overview/applications?from=now-1h&to=now" || true)
  case "$r" in *"\"id\":\"$A\""*) break ;; esac
  case "$r" in *"cache lag"*)
    [ $((SECONDS + 240)) -lt $end ] || end=$((SECONDS + 240))
    [ $end -lt $cap ] || end=$cap ;;
  esac
  if [ $SECONDS -ge $end ]; then
    echo "Coroot does not list %[1]s after $((SECONDS / 60)) minutes"
    printf '%%s' "$r" | grep -o '"message":"[^"]*"' | head -3 || true
    exit 1
  fi
  sleep 2
done
`, container)
}

func corootClientSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	configure := StepID(n.Name, c.Keyword, "configure")
	srv := c.Get("server")
	t, err := corootTargetOf(n, c)
	if err == nil && !hasKeyword(x.Node(srv), "coroot-server") {
		err = fmt.Errorf("coroot-client: server=%s runs no coroot-server", srv)
	}
	if err != nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return err }})
		return
	}
	deps := []string{BootStep(n.Name), StepID(srv, "coroot-server", "configure")}
	for _, ph := range []string{"configure", "initiate", "join", "replicate", "start", "verify", "group"} {
		if id := StepID(n.Name, t.Comp.Keyword, ph); g.Has(id) {
			deps = append(deps, id)
		}
	}
	pgss := isPostgres(t.Comp.Keyword) && n.Provider == plan.ProviderOS && t.Comp.Get("master") == "" && !hasKeyword(n, "patroni")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 18 * time.Minute,
		Run: func(ctx context.Context) error {
			if pgss {
				// Coroot reads query statistics from pg_stat_statements.
				if _, err := x.Exec(ctx, n.Name, pgEnv(pgMajor(t.Comp))+`cur=$(pg $BIN/psql -X -qtA -h /var/run/postgresql -c 'SHOW shared_preload_libraries')
case ",$cur," in *,pg_stat_statements,*) ;; *)
  [ -n "$cur" ] && cur="$cur,"
  pg $BIN/psql -X -q -h /var/run/postgresql -c "ALTER SYSTEM SET shared_preload_libraries = '${cur}pg_stat_statements'"
  systemctl restart "$SVC"
  for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done ;;
esac
pg $BIN/psql -X -q -h /var/run/postgresql -c 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements'
`); err != nil {
					return err
				}
			}
			body, _ := json.Marshal(map[string]any{"type": t.Type, "port": t.Port, "enabled": true,
				"credentials": map[string]string{"username": t.User, "password": t.Pass}})
			_, err := x.Exec(ctx, srv, corootApp(x.Container(n.Name))+fmt.Sprintf(`out=$(curl -m 15 -s -w '\n%%{http_code}' -b $J -H 'Content-Type: application/json' -d %s "$C/api/project/$P/app/$A/instrumentation/%s") || true
[ "$(echo "$out" | tail -1)" = 200 ] || { echo "Coroot refused the %s credentials: $out"; exit 1; }
`, shellQuote(string(body)), t.Type, t.Type))
			return err
		},
	})
}

// corootUpMetric is the metric Coroot's cluster agent sets to 1 once it
// logs in to a database of that type.
var corootUpMetric = map[string]string{"mysql": "mysql_up", "postgres": "pg_up", "mongodb": "mongo_up", "redis": "redis_up"}

func corootClientChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	srv := c.Get("server")
	t, err := corootTargetOf(n, c)
	return []Check{{Name: "Coroot lists " + n.Name + " and collects its database metrics", Timeout: 5 * time.Minute, Run: func(ctx context.Context) error {
		if err != nil {
			return err
		}
		metric := corootUpMetric[t.Type]
		// The cluster agent labels database metrics with the address it
		// scrapes: the node's IP and the database port.
		_, err := x.Exec(ctx, srv, corootApp(x.Container(n.Name))+fmt.Sprintf(`ip=$(getent hosts %[4]s | awk '{print $1; exit}')
[ -n "$ip" ] || { echo "cannot resolve %[4]s"; exit 1; }
for i in $(seq 1 150); do
  curl -m 15 -sf "http://%[1]s:9090/api/v1/query" --data-urlencode "query=%[2]s{address=\"$ip:%[3]s\"} == 1" | grep -q '"value"' && exit 0
  sleep 1
done
echo "Prometheus has no %[2]s == 1 for $ip:%[3]s after 150 s"; exit 1
`, corootSidecar(srv, "prometheus"), metric, t.Port, n.Name))
		return err
	}}}
}

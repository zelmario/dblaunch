package recipes

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// FastRecipe deploys a keyword from a vendor image (--fast or
// docker-image): no OS packages and no systemd, the image's own
// entrypoint runs the server. Credentials are the same as on OS nodes.
type FastRecipe struct {
	// Image is the default repository; the tag comes from the version.
	Image string
	// DefaultTag is the tag of an unpinned keyword the catalogue does
	// not know; "latest" when empty.
	DefaultTag string
	// Run returns the container's environment, extra docker run
	// arguments, and the command (after the image).
	Run func(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string)
	// StartAfter lists steps the container must wait for before it is
	// created, for example a replica that copies its source at startup.
	StartAfter func(x *Ctx, n *plan.Node, c *plan.Component) []string
	// Steps configure the running container. They depend on BootStep.
	Steps  func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component)
	Checks func(x *Ctx, n *plan.Node, c *plan.Component) []Check
	// Prepare, when set, initializes a data directory once per image and
	// settings, and saves it as a derived image that deploys start from.
	Prepare func(c *plan.Component) *Prepare
	// Companion recipes run next to the node's main image (pmm-client,
	// coroot-client): their Steps join the main recipe's, and their
	// Checks run as their own. A companion alone on a node is the main
	// recipe.
	Companion bool
	// Tag, when set, maps a version to the image tag (pmm-client:3.7.0-7
	// runs percona/pmm-client:3.7.0).
	Tag func(spec string) string
}

// Prepare describes how to make a prepared image.
type Prepare struct {
	Dir   string   // data directory baked into the image (not a volume)
	Owner string   // owner of Dir
	Env   []string // environment of the preparing container
	Cmd   []string // arguments after the image
	Ready string   // script that succeeds once initialization is complete
	Clean string   // script run before the container is stopped
}

var fastRegistry = map[string]FastRecipe{}

func registerFast(keyword string, r FastRecipe) { fastRegistry[keyword] = r }

// HasFast reports whether a keyword can run from its image.
func HasFast(keyword string) bool { _, ok := fastRegistry[keyword]; return ok }

// LookupFast returns the image recipe of a keyword.
func LookupFast(keyword string) (FastRecipe, bool) {
	r, ok := fastRegistry[keyword]
	if ok {
		r.Steps = withCompanions(r.Steps)
	}
	return r, ok
}

// MainFast returns the component whose image a node runs: the first
// non-companion image keyword, else the first companion (pmm-client alone
// on its node). Callers should use it instead of the first LookupFast hit,
// so "pmm-client:... ps:8.4" runs Percona Server with a sidecar.
func MainFast(n *plan.Node) (*plan.Component, FastRecipe, bool) {
	var comp *plan.Component
	for _, c := range n.Components {
		r, ok := fastRegistry[c.Keyword]
		if !ok {
			continue
		}
		if !r.Companion {
			comp = c
			break
		}
		if comp == nil && r.Run != nil {
			comp = c
		}
	}
	if comp == nil {
		return nil, FastRecipe{}, false
	}
	r, _ := LookupFast(comp.Keyword)
	return comp, r, true
}

// withCompanions adds the steps of the node's other components that are
// companions, so a main image recipe brings them along.
func withCompanions(steps func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component)) func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	return func(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
		if steps != nil {
			steps(g, x, n, c)
		}
		for _, o := range n.Components {
			if o == c {
				continue
			}
			if cr, ok := fastRegistry[o.Keyword]; ok && cr.Companion && cr.Steps != nil {
				cr.Steps(g, x, n, o)
			}
		}
	}
}

// ImageRef returns the image a component runs: docker-image=<ref> when
// given, else the recipe's repository with the version as tag.
func ImageRef(r FastRecipe, c *plan.Component, defaultTag string) string {
	if c.Image != "" && c.Image != "true" {
		if strings.Contains(c.Image, ":") || strings.Contains(c.Image, "@") {
			return c.Image
		}
		if defaultTag == "" {
			defaultTag = r.DefaultTag
		}
		return c.Image + ":" + tagFor(c, defaultTag)
	}
	if defaultTag == "" {
		defaultTag = r.DefaultTag
	}
	return r.Image + ":" + tagFor(c, defaultTag)
}

func tagFor(c *plan.Component, def string) string {
	if c.Spec != "" && c.Spec != "latest" {
		if r, ok := fastRegistry[c.Keyword]; ok && r.Tag != nil {
			return r.Tag(c.Spec)
		}
		return c.Spec
	}
	if def != "" {
		return def
	}
	return "latest"
}

func init() {
	mysql := FastRecipe{Run: mysqlFastRun, Steps: mysqlFastSteps, Checks: mysqlChecks, Prepare: mysqlPrepare}
	ps := mysql
	ps.Image = "percona/percona-server"
	registerFast("percona-server", ps)
	my := mysql
	my.Image = "container-registry.oracle.com/mysql/community-server"
	registerFast("mysql", my)
	registerFast("mariadb", FastRecipe{Image: "mariadb", Run: mariadbFastRun, Steps: mariadbFastSteps,
		Checks: mariadbChecks, Prepare: mariadbPrepare})

	pg := FastRecipe{Run: pgFastRun, StartAfter: pgFastStartAfter, Steps: pgFastSteps, Checks: pgFastChecks}
	pg.Image = "postgres"
	registerFast("postgresql", pg)
	ppg := pg
	ppg.Image = "percona/percona-distribution-postgresql"
	registerFast("percona-postgresql", ppg)

	mongo := FastRecipe{Run: mongoFastRun, Steps: mongoFastSteps, Checks: mongoChecks}
	psmdb := mongo
	psmdb.Image = "percona/percona-server-mongodb"
	registerFast("percona-server-mongodb", psmdb)
	mdb := mongo
	mdb.Image = "mongo"
	registerFast("mongodb", mdb)
}

// ---- MySQL family ----

// mysqlDataDir is where prepared MySQL images keep their data: the
// images declare /var/lib/mysql a volume, which a commit would not keep.
const mysqlDataDir = "/var/lib/mysql-dblaunch"

func mysqlPrepare(c *plan.Component) *Prepare {
	pass := c.Get("password")
	return &Prepare{
		Dir: mysqlDataDir, Owner: "mysql",
		Env:   []string{"MYSQL_ROOT_PASSWORD=" + pass, "MYSQL_ROOT_HOST=%"},
		Cmd:   []string{"--datadir=" + mysqlDataDir},
		Ready: "MYSQL_PWD=" + shellQuote(pass) + " mysql -h127.0.0.1 -uroot -N -e 'SELECT 1' >/dev/null 2>&1",
		// Each node generates its own server UUID at first start.
		Clean: "rm -f " + mysqlDataDir + "/auto.cnf",
	}
}

func mysqlFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	env = []string{"MYSQL_ROOT_PASSWORD=" + c.Get("password"), "MYSQL_ROOT_HOST=%"}
	v := c.Spec
	cmd = []string{
		"--datadir=" + mysqlDataDir,
		"--server-id=" + mysqlServerID(n, c), "--report-host=" + n.Name, "--log-bin=mysqld-bin",
		"--innodb-buffer-pool-size=512M", "--loose-percona-telemetry-disable=1",
	}
	if c.Has("nogtid") {
		cmd = append(cmd, "--gtid-mode=OFF", "--enforce-gtid-consistency=OFF")
	} else {
		cmd = append(cmd, "--gtid-mode=ON", "--enforce-gtid-consistency=ON")
	}
	if v == "" || atLeast(v, "8.4") {
		cmd = append(cmd, "--loose-mysql-native-password=ON")
	}
	if c.Has("group-replication") {
		// The same settings as on an OS node, as server options.
		for _, l := range strings.Split(grFillConfig(grConfig(n, c, mysqlVersion(c)), x, n, c), "\n") {
			if l != "" {
				cmd = append(cmd, "--"+l)
			}
		}
	}
	return env, nil, cmd
}

// mysqlServerID is server-id= when given, else the node number plus one.
func mysqlServerID(n *plan.Node, c *plan.Component) string {
	if id := c.Get("server-id"); id != "" {
		return id
	}
	return fmt.Sprint(n.Index + 1)
}

func mysqlFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pass := c.Get("password")
	configure := StepID(n.Name, c.Keyword, "configure")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			// The entrypoint initializes, restarts the server, and only the
			// final server listens on TCP.
			// Write root's client file only once the final server is up: the
			// entrypoint's own client calls would read it too early.
			script := fmt.Sprintf(`export MYSQL_PWD=%[1]s
ok=0
for i in $(seq 1 3000); do mysql -h127.0.0.1 -uroot -N -e 'SELECT 1' >/dev/null 2>&1 && { ok=1; break; }; sleep 0.1; done
[ $ok = 1 ] || { echo "MySQL did not accept connections"; exit 1; }
printf '[client]\nuser=root\npassword=%%s\n' %[2]s > /root/.my.cnf
chmod 600 /root/.my.cnf
`, shellQuote(pass), shellQuote(`"`+pass+`"`))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if c.Has("group-replication") {
		grSteps(g, x, n, c)
		return
	}
	src := c.Get("master")
	if src == "" {
		return
	}
	srcComp := mysqlComponent(x.Node(src))
	if srcComp == nil {
		srcComp = pxcComponent(x.Node(src))
	}
	if srcComp == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MySQL server to replicate from", src) }})
		return
	}
	replicate := StepID(n.Name, c.Keyword, "replicate")
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, StepID(src, srcComp.Keyword, "configure")},
		Run: func(ctx context.Context) error {
			return mysqlReplicate(ctx, x, n.Name, src, c, c.Get("user"), pass)
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Timeout: time.Minute, Deps: []string{replicate},
		Run: func(ctx context.Context) error { return mysqlVerifyCurrent(ctx, x, n.Name, src) },
	})
}

// ---- MariaDB ----

func mariadbPrepare(c *plan.Component) *Prepare {
	pass := c.Get("password")
	return &Prepare{
		Dir: mysqlDataDir, Owner: "mysql",
		Env:   []string{"MARIADB_ROOT_PASSWORD=" + pass, "MARIADB_ROOT_HOST=%"},
		Cmd:   []string{"--datadir=" + mysqlDataDir},
		Ready: "c=mariadb; command -v mariadb >/dev/null || c=mysql; MYSQL_PWD=" + shellQuote(pass) + " $c -h127.0.0.1 -uroot -N -e 'SELECT 1' >/dev/null 2>&1",
	}
}

func mariadbFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	env = []string{"MARIADB_ROOT_PASSWORD=" + c.Get("password"), "MARIADB_ROOT_HOST=%"}
	cmd = []string{
		"--datadir=" + mysqlDataDir,
		"--server-id=" + mysqlServerID(n, c), "--report-host=" + n.Name, "--log-bin=mysqld-bin",
		"--log-slave-updates=ON", "--binlog-format=ROW", "--innodb-buffer-pool-size=512M",
	}
	return env, nil, cmd
}

func mariadbFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	user, pass := c.Get("user"), c.Get("password")
	configure := StepID(n.Name, c.Keyword, "configure")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			// Recent images ship only the mariadb client names: mysql keeps
			// working for users and scripts that call it.
			script := mariadbClientNames + fmt.Sprintf(`export MYSQL_PWD=%[1]s
ok=0
for i in $(seq 1 3000); do mysql -h127.0.0.1 -uroot -N -e 'SELECT 1' >/dev/null 2>&1 && { ok=1; break; }; sleep 0.1; done
[ $ok = 1 ] || { echo "MariaDB did not accept connections"; exit 1; }
printf '[client]\nuser=root\npassword=%%s\n' %[2]s > /root/.my.cnf
chmod 600 /root/.my.cnf
`, shellQuote(pass), shellQuote(`"`+pass+`"`))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	src := c.Get("master")
	if src == "" {
		return
	}
	srcComp := componentOf(x.Node(src), isMariaDB)
	if srcComp == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MariaDB server to replicate from", src) }})
		return
	}
	replicate := StepID(n.Name, c.Keyword, "replicate")
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 2 * time.Minute,
		Deps: []string{configure, StepID(src, srcComp.Keyword, "configure")},
		Run:  func(ctx context.Context) error { return mariadbReplicate(ctx, x, n.Name, src, c, user, pass) },
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Timeout: time.Minute, Deps: []string{replicate},
		Run: func(ctx context.Context) error { return mysqlVerifyCurrent(ctx, x, n.Name, src) },
	})
}

// ---- PostgreSQL family ----

func pgFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	pass := c.Get("password")
	env = []string{"POSTGRES_PASSWORD=" + pass, "PGUSER=postgres", "PGPASSWORD=" + pass}
	src := c.Get("master")
	conf := []string{"-c", "listen_addresses=*"}
	if pgLogicalWALFast(x, n, c) {
		conf = append(conf, "-c", "wal_level=logical")
	}
	// opts-file settings as server options: plan checked the file.
	if params, order, err := pgOptsParameters(c); err == nil {
		for _, k := range order {
			conf = append(conf, "-c", k+"="+params[k])
		}
	}
	if src == "" || c.Get("wal") == "logical" {
		return env, nil, append([]string{"postgres"}, conf...)
	}
	// A streaming replica copies its source before the server starts.
	script := fmt.Sprintf(`set -e
d=${PGDATA:-/var/lib/postgresql/data}
until pg_isready -q -h %[1]s; do sleep 0.2; done
if [ ! -s "$d/PG_VERSION" ]; then
  mkdir -p "$d"
  pg_basebackup -h %[1]s -U postgres -D "$d" -S slot_%[2]s -X stream -R -c fast --no-sync
  chmod 700 "$d"
fi
for e in /usr/local/bin/docker-entrypoint.sh /docker-entrypoint.sh /entrypoint.sh; do
  [ -x "$e" ] && exec "$e" postgres %[3]s "$@"
done
exec postgres %[3]s "$@"
`, src, n.Name, shellJoin(conf))
	return env, []string{"--entrypoint", "/bin/sh"}, []string{"-c", script}
}

func pgLogicalWALFast(x *Ctx, n *plan.Node, c *plan.Component) bool { return pgLogicalWAL(x, n, c) }

func pgFastStartAfter(x *Ctx, n *plan.Node, c *plan.Component) []string {
	src := c.Get("master")
	if src == "" || c.Get("wal") == "logical" {
		return nil
	}
	if sc := pgComponent(x.Node(src)); sc != nil {
		return []string{StepID(src, sc.Keyword, "configure")}
	}
	return nil
}

// pgFastEnv is the prologue of scripts run in a PostgreSQL image: psql
// connects as postgres over the local socket.
const pgFastEnv = `export PGUSER=postgres
pg() { "$@"; }
BIN=$(dirname "$(command -v psql)")
`

func pgFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	src := c.Get("master")
	logical := c.Get("wal") == "logical"
	configure := StepID(n.Name, c.Keyword, "configure")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			if _, _, err := pgOptsParameters(c); err != nil {
				return err
			}
			script := pgFastEnv + `for i in $(seq 1 3000); do
  pg_isready -q -h 127.0.0.1 && psql -h 127.0.0.1 -X -tAc 'SELECT 1' >/dev/null 2>&1 && break
  sleep 0.1
done
pg_isready -h 127.0.0.1
hba=$(psql -X -tAc 'SHOW hba_file')
grep -q '^# dblaunch' "$hba" || {
  printf '# dblaunch\nhost replication all 0.0.0.0/0 md5\nhost all all 0.0.0.0/0 md5\n' >> "$hba"
  psql -X -qtAc 'SELECT pg_reload_conf()' >/dev/null
}
`
			// Slots for the streaming replicas of this node, a replica
			// itself included: a cascading replica copies from it.
			for _, o := range x.Plan.Nodes {
				if oc := pgComponent(o); oc != nil && oc.Get("master") == n.Name && oc.Get("wal") != "logical" {
					script += fmt.Sprintf("psql -X -qtAc \"SELECT 1 FROM pg_create_physical_replication_slot('slot_%[1]s') WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = 'slot_%[1]s')\" >/dev/null\n", o.Name)
				}
			}
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if src == "" {
		return
	}
	verify := StepID(n.Name, c.Keyword, "verify")
	if logical {
		replicate := StepID(n.Name, c.Keyword, "replicate")
		g.Add(engine.Step{
			ID: replicate, Node: n.Name, Timeout: 5 * time.Minute,
			Deps: []string{configure, StepID(src, pgComponent(x.Node(src)).Keyword, "configure")},
			Run:  func(ctx context.Context) error { return pgFastLogical(ctx, x, n.Name, src, c) },
		})
		g.Add(engine.Step{ID: verify, Node: n.Name, Timeout: time.Minute, Deps: []string{replicate},
			Run: func(ctx context.Context) error { return pgFastVerifyLogical(ctx, x, n.Name, src, c) }})
		return
	}
	g.Add(engine.Step{ID: verify, Node: n.Name, Timeout: time.Minute, Deps: []string{configure},
		Run: func(ctx context.Context) error { return pgFastVerifyStreaming(ctx, x, n.Name, src) }})
}

func pgFastLogical(ctx context.Context, x *Ctx, replica, src string, c *plan.Component) error {
	db := c.Get("logical-db")
	if db == "" {
		db = "sbtest"
	}
	pass := c.Get("password")
	setup := fmt.Sprintf(`psql -X -q -v ON_ERROR_STOP=1 <<'DBLAUNCH_SQL'
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sbtest') THEN CREATE ROLE sbtest LOGIN PASSWORD %s; END IF; END $$;
SELECT 'CREATE DATABASE %[2]s OWNER sbtest' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = '%[2]s')\gexec
DBLAUNCH_SQL
`, sqlString(pass), db)
	pub := fmt.Sprintf(`psql -X -q -v ON_ERROR_STOP=1 -d %[1]s <<'DBLAUNCH_SQL'
CREATE TABLE IF NOT EXISTS dblaunch_logical (id bigint PRIMARY KEY);
SELECT 'CREATE PUBLICATION %[1]s_publication FOR ALL TABLES' WHERE NOT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = '%[1]s_publication')\gexec
DBLAUNCH_SQL
`, db)
	if _, err := x.Exec(ctx, src, pgFastEnv+setup+pub); err != nil {
		return err
	}
	sub := fmt.Sprintf(`pg_dump -s -h %[2]s %[1]s | psql -X -q -d %[1]s >/dev/null
psql -X -q -v ON_ERROR_STOP=1 -d %[1]s <<'DBLAUNCH_SQL'
SELECT 'CREATE SUBSCRIPTION %[1]s_%[3]s_subscription CONNECTION ''host=%[2]s port=5432 user=postgres password=%[4]s dbname=%[1]s'' PUBLICATION %[1]s_publication' WHERE NOT EXISTS (SELECT 1 FROM pg_subscription WHERE subname = '%[1]s_%[3]s_subscription')\gexec
DBLAUNCH_SQL
`, db, src, replica, strings.ReplaceAll(pass, "'", "''''"))
	_, err := x.Exec(ctx, replica, pgFastEnv+setup+sub)
	return err
}

func pgFastVerifyLogical(ctx context.Context, x *Ctx, replica, src string, c *plan.Component) error {
	db := c.Get("logical-db")
	if db == "" {
		db = "sbtest"
	}
	// A row inserted on the source must reach the subscriber.
	id := fmt.Sprint(time.Now().UnixNano())
	if _, err := x.Exec(ctx, src, pgFastEnv+"psql -X -q -d "+db+" -c 'INSERT INTO dblaunch_logical VALUES ("+id+")'"); err != nil {
		return err
	}
	err := waitFor(ctx, 30*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, pgFastEnv+"psql -X -tA -d "+db+" -c 'SELECT count(*) FROM dblaunch_logical WHERE id = "+id+"'")
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == "1", "a row inserted on " + src + " has not reached " + replica, nil
	})
	if _, derr := x.Exec(ctx, src, pgFastEnv+"psql -X -q -d "+db+" -c 'DELETE FROM dblaunch_logical WHERE id = "+id+"'"); err == nil {
		err = derr
	}
	return err
}

func pgFastVerifyStreaming(ctx context.Context, x *Ctx, replica, src string) error {
	tbl := "dblaunch_verify_" + replica
	// A cascading replica's source is read-only: write on the primary.
	src = pgChainTop(x, src)
	if _, err := x.Exec(ctx, src, pgFastEnv+"psql -X -q -c 'CREATE TABLE IF NOT EXISTS "+tbl+" (id int)'"); err != nil {
		return err
	}
	err := waitFor(ctx, 60*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, pgFastEnv+"psql -X -tAc \"SELECT pg_is_in_recovery()::text || ' ' || (to_regclass('"+tbl+"') IS NOT NULL)::text\" 2>&1 || true")
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == "true true", "replica: " + strings.TrimSpace(out), nil
	})
	if _, derr := x.Exec(ctx, src, pgFastEnv+"psql -X -q -c 'DROP TABLE IF EXISTS "+tbl+"'"); err == nil {
		err = derr
	}
	return err
}

func pgFastChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	checks := []Check{{Name: "psql works without a password", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, pgFastEnv+"psql -X -tAc 'SELECT 1' >/dev/null")
		return err
	}}}
	src := c.Get("master")
	if src == "" {
		return checks
	}
	if c.Get("wal") == "logical" {
		return append(checks, Check{Name: "subscribed to " + src + " and a row reaches it", Run: func(ctx context.Context) error {
			return pgFastVerifyLogical(ctx, x, n.Name, src, c)
		}})
	}
	return append(checks, Check{Name: "streams from " + src + " and a write reaches it", Run: func(ctx context.Context) error {
		return pgFastVerifyStreaming(ctx, x, n.Name, src)
	}})
}

// ---- MongoDB family ----

func mongoFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	rs := c.Get("replica-set")
	mongod := "mongod --bind_ip_all --port 27017 --auth --wiredTigerCacheSizeGB 1"
	if rs != "" {
		mongod += " --replSet " + rs + " --keyFile /etc/dblaunch-keyfile"
	}
	switch c.Get("role") {
	case "shard":
		mongod += " --shardsvr --port 27017"
	case "cfg":
		mongod += " --configsvr --port 27017"
	}
	// The keyfile must exist, owned by the user mongod runs as, before it
	// starts. Official images start as root and drop to "mongodb"; the
	// Percona image already runs as its own user.
	script := "set -e\n"
	if rs != "" {
		script += fmt.Sprintf(`u=$(id -un); id mongodb >/dev/null 2>&1 && [ "$u" = root ] && u=mongodb
printf '%%s\n' %s > /etc/dblaunch-keyfile 2>/dev/null || { printf '%%s\n' %s > /tmp/dblaunch-keyfile; ln -sf /tmp/dblaunch-keyfile /etc/dblaunch-keyfile 2>/dev/null || true; }
kf=/etc/dblaunch-keyfile; [ -f "$kf" ] || kf=/tmp/dblaunch-keyfile
chmod 400 "$kf"; [ "$(id -u)" = 0 ] && chown "$u" "$kf"
`, shellQuote(mongoKeyfile(x.Scope.Namespace, rs)), shellQuote(mongoKeyfile(x.Scope.Namespace, rs)))
		mongod = strings.Replace(mongod, "/etc/dblaunch-keyfile", "$kf", 1)
	}
	script += `for e in /usr/local/bin/docker-entrypoint.sh /entrypoint.sh /docker-entrypoint.sh; do
  [ -x "$e" ] && exec "$e" ` + mongod + ` "$@"
done
exec ` + mongod + " \"$@\"\n"
	return nil, []string{"--entrypoint", "/bin/sh"}, []string{"-c", script}
}

func mongoFastSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	rs := c.Get("replica-set")
	user, pass := c.Get("user"), c.Get("password")
	uri := mongoURI(user, pass)
	configure := StepID(n.Name, c.Keyword, "configure")
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			// Some images set HOME elsewhere (/data/db in the official one).
			script := fmt.Sprintf(`for d in /root "$HOME"; do printf 'db = connect(%%s);\n' %[1]s | tee "$d/.mongoshrc.js" > "$d/.mongorc.js" 2>/dev/null || true; done
for i in $(seq 1 1200); do (exec 3<>/dev/tcp/127.0.0.1/27017) 2>/dev/null && exit 0; sleep 0.05; done
echo "mongod is not listening on 27017"; exit 1
`, shellQuote(`"`+uri+`"`))
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	src := c.Get("master")
	if rs == "" || src == "" {
		g.Add(engine.Step{
			ID: StepID(n.Name, c.Keyword, "initiate"), Node: n.Name, Deps: []string{configure}, Timeout: 2 * time.Minute,
			Run: func(ctx context.Context) error {
				if _, err := x.Exec(ctx, n.Name, mongoInitiateScript(n.Name, rs, c.Get("role") == "cfg", user, pass)); err != nil {
					return err
				}
				// anydbver's image mode logged in as admin with the default
				// MySQL password; keep that login working too.
				// Only a primary takes the user: a rerun after a failover
				// finds this node a secondary, and the user already exists.
				script := mongosh(uri, `if (db.hello().isWritablePrimary) {
try { db.getSiblingDB("admin").createUser({user: "admin", pwd: "`+keywords.DefaultPassword+`", roles: ["root"]}); }
catch (e) { if (e.code !== 51003) throw e; } }`)
				_, err := x.Exec(ctx, n.Name, script)
				return err
			},
		})
		return
	}
	// master= may name a secondary: the set's first member initiates it,
	// and rs.add goes to whoever is primary through the set's address.
	root := mongoRoot(x, n.Name)
	srcComp := mongoComponent(x.Node(root))
	if srcComp == nil || root == n.Name {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "join"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no MongoDB server to join", src) }})
		return
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "join"), Node: n.Name, Timeout: 3 * time.Minute,
		Deps: []string{configure, StepID(root, srcComp.Keyword, "initiate")},
		Run: func(ctx context.Context) error {
			if _, err := x.Exec(ctx, root, mongoAddMemberScript(n.Name, rs, root, user, pass)); err != nil {
				return err
			}
			_, err := x.Exec(ctx, n.Name, mongoWaitSecondaryScript(n.Name, user, pass))
			return err
		},
	})
}

func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

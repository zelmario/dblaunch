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

// PostgreSQL: PGDG PostgreSQL and Percona Distribution for PostgreSQL.
// Kept as anydbver users know it: user postgres with password
// "secret", listening on every interface, md5 from any
// host (replication included), and root running psql without a password.
func init() {
	r := Recipe{Image: pgImage, Steps: pgSteps, Checks: pgChecks}
	register("postgresql", r)
	register("percona-postgresql", r)
}

func isPostgres(kw string) bool { return kw == "postgresql" || kw == "percona-postgresql" }

// pgMajor returns the major version: "17" for 17.2, "9.6" for 9.6.24.
func pgMajor(c *plan.Component) string {
	v := c.Spec
	if c.Release != nil {
		v = c.Release.Version
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' })
	if len(parts) == 0 {
		return ""
	}
	if parts[0] == "9" && len(parts) > 1 {
		return "9." + parts[1]
	}
	return parts[0]
}

// pgEnv is a shell prologue that finds the binaries, data directory,
// configuration directory and unit of a major version, on EL and Debian.
func pgEnv(major string) string {
	return fmt.Sprintf(`MAJ=%s
if [ -x /usr/pgsql-$MAJ/bin/initdb ]; then
  BIN=/usr/pgsql-$MAJ/bin; DATA=/var/lib/pgsql/$MAJ/data; CONF=$DATA; SVC=postgresql-$MAJ
else
  BIN=/usr/lib/postgresql/$MAJ/bin; DATA=/var/lib/postgresql/$MAJ/main; CONF=/etc/postgresql/$MAJ/main; SVC=postgresql@$MAJ-main
fi
# Run as postgres without a login shell (su - costs 0.25 s each time).
PGH=$(getent passwd postgres | cut -d: -f6)
pg() { (cd /tmp && runuser -u postgres -- env HOME="$PGH" "$@"); }
`, major)
}

func pgImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	if err := pgTDECheck(c); err != nil {
		return images.Install{}, err
	}
	maj := pgMajor(c)
	// The cluster is created in the image (Debian packages create it on
	// install), so a deploy only configures and starts it.
	// One line, for a Dockerfile RUN.
	initdb := fmt.Sprintf("MAJ=%s; if [ -x /usr/pgsql-$MAJ/bin/initdb ]; then BIN=/usr/pgsql-$MAJ/bin; DATA=/var/lib/pgsql/$MAJ/data; SVC=postgresql-$MAJ; "+
		"else BIN=/usr/lib/postgresql/$MAJ/bin; DATA=/var/lib/postgresql/$MAJ/main; SVC=postgresql@$MAJ-main; fi; ", maj)
	post := []string{
		initdb + `if [ ! -f "$DATA/PG_VERSION" ]; then su - postgres -c "$BIN/initdb -D $DATA" >/dev/null; fi; ` +
			disableUnits(`"$SVC"`, "postgresql"),
	}
	pkgs := append(withKerberosClient(c, o, r.Packages), pgTDEPackages(c, o)...)
	post = append(pgTDEPost(c), post...)
	return images.Install{Repo: r.Repo, Repos: perconaDeps(r.Repo), Packages: pkgs, Post: post}, nil
}

func pgSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	user, pass := c.Get("user"), c.Get("password")
	src := c.Get("master")
	logical := c.Get("wal") == "logical"
	configure := StepID(n.Name, c.Keyword, "configure")
	startNow := src == "" || logical
	if c.Get("start-db") == "0" && !hasKeyword(n, "patroni") {
		// Installed and configured, not started: as anydbver's start-db=0.
		g.Add(engine.Step{
			ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
			Run: func(ctx context.Context) error {
				opts, err := pgOptsFileScript(c)
				if err != nil {
					return err
				}
				_, err = x.Exec(ctx, n.Name, opts+pgConfigureScript(c, user, pass, false, pgLogicalWAL(x, n, c)))
				return err
			},
		})
		return
	}
	switch {
	case hasKeyword(n, "patroni"):
		sqlLoadSteps(g, x, n, c, []string{StepID(n.Name, "patroni", "start")})
		pgTDESteps(g, x, n, c, StepID(n.Name, "patroni", "start"))
	case startNow:
		sqlLoadSteps(g, x, n, c, []string{configure})
	default:
		sqlLoadSteps(g, x, n, c, []string{StepID(n.Name, c.Keyword, "replicate")})
	}
	if hasKeyword(n, "patroni") {
		// Patroni creates, starts and replicates the server: only the
		// client setup is done here.
		g.Add(engine.Step{
			ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := x.Exec(ctx, n.Name, pgConfigureScript(c, user, pass, false, false))
				return err
			},
		})
		return
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			opts, err := pgOptsFileScript(c)
			if err != nil {
				return err
			}
			script := opts + pgConfigureScript(c, user, pass, startNow, pgLogicalWAL(x, n, c))
			preload := pgTDEConf(c)
			if hasKeyword(n, "repmgr") {
				// repmgrd needs its library loaded, and pg_rewind hints.
				preload = append(preload, "repmgr")
				script = strings.Replace(script, "listen_addresses = '*'\n", "listen_addresses = '*'\nwal_log_hints = on\n", 1)
			}
			if len(preload) > 0 {
				script = strings.Replace(script, "listen_addresses = '*'\n",
					"listen_addresses = '*'\nshared_preload_libraries = '"+strings.Join(preload, ",")+"'\n", 1)
			}
			if hasKeyword(n, "pgbackrest") {
				// Archive to pgBackRest from the first start, so its setup
				// needs no restart while replicas copy this server.
				script = strings.Replace(script, "listen_addresses = '*'\n",
					"listen_addresses = '*'\narchive_mode = on\narchive_command = 'pgbackrest --stanza=db archive-push %p'\narchive_timeout = 60\n", 1)
			}
			_, err = x.Exec(ctx, n.Name, script)
			return err
		},
	})
	if src == "" || logical {
		pgTDESteps(g, x, n, c, configure)
	}
	if src == "" {
		if c.Has("clustercheck") {
			pgClustercheckSteps(g, x, n, c, configure)
		}
		return
	}
	srcComp := pgComponent(x.Node(src))
	if srcComp == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "replicate"), Node: n.Name, Deps: []string{configure},
			Run: func(context.Context) error { return fmt.Errorf("%s runs no PostgreSQL server to replicate from", src) }})
		return
	}
	replicate := StepID(n.Name, c.Keyword, "replicate")
	if c.Has("clustercheck") {
		pgClustercheckSteps(g, x, n, c, replicate)
	}
	repDeps := []string{configure, StepID(src, srcComp.Keyword, "configure")}
	if pgTDE(srcComp) != "" && srcComp.Get("master") == "" {
		repDeps = append(repDeps, StepID(src, srcComp.Keyword, "tde"))
	}
	if srcComp.Get("master") != "" && !hasKeyword(x.Node(src), "patroni") && srcComp.Get("start-db") != "0" {
		// A cascading replica copies its source once that one has a copy.
		repDeps = append(repDeps, StepID(src, srcComp.Keyword, "replicate"))
	}
	if logical && pgTDE(c) != "" {
		repDeps = append(repDeps, StepID(n.Name, c.Keyword, "tde"))
	}
	g.Add(engine.Step{
		ID: replicate, Node: n.Name, Timeout: 10 * time.Minute, Deps: repDeps,
		Run: func(ctx context.Context) error {
			if logical {
				return pgLogical(ctx, x, n.Name, src, c, pass)
			}
			if pgTDE(srcComp) != "" && pgTDE(c) == "" {
				return fmt.Errorf("%s encrypts with pg_tde: add tde to %s too, so it can read the copy", src, n.Name)
			}
			if pgTDE(c) != "" {
				if err := pgTDECopyKeys(ctx, x, src, n.Name, c); err != nil {
					return err
				}
			}
			return pgStreaming(ctx, x, n.Name, src, c, user, pass)
		},
	})
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: []string{replicate}, Timeout: time.Minute,
		Run: func(ctx context.Context) error {
			if logical {
				return pgVerifyLogical(ctx, x, n.Name, src, c)
			}
			return pgVerifyStreaming(ctx, x, n.Name, src)
		},
	})
}

func pgComponent(n *plan.Node) *plan.Component {
	if n == nil {
		return nil
	}
	for _, c := range n.Components {
		if isPostgres(c.Keyword) {
			return c
		}
	}
	return nil
}

// pgLogicalWAL reports whether a node needs wal_level=logical: it asked
// for it, or a subscriber names it as its source.
func pgLogicalWAL(x *Ctx, n *plan.Node, c *plan.Component) bool {
	if c.Get("wal") == "logical" {
		return true
	}
	for _, o := range x.Plan.Nodes {
		if pc := pgComponent(o); pc != nil && pc.Get("master") == n.Name && pc.Get("wal") == "logical" {
			return true
		}
	}
	return false
}

func pgConfigureScript(c *plan.Component, user, pass string, start, logicalWAL bool) string {
	var b strings.Builder
	b.WriteString(pgEnv(pgMajor(c)))
	b.WriteString(`if ! grep -q '^# dblaunch' "$CONF/postgresql.conf"; then
cat >> "$CONF/postgresql.conf" <<'DBLAUNCH_CONF'
# dblaunch
listen_addresses = '*'
DBLAUNCH_CONF
`)
	if atLeast(pgMajor(c), "14") {
		// Startup after a base backup syncs the data directory; one syncfs
		// call is much faster than an fsync per file on overlayfs.
		b.WriteString("echo \"recovery_init_sync_method = syncfs\" >> \"$CONF/postgresql.conf\"\n")
	}
	if logicalWAL {
		b.WriteString("echo \"wal_level = logical\" >> \"$CONF/postgresql.conf\"\n")
	}
	// Last, so opts-file wins. The file lives outside the data directory:
	// on EL a replica's postgresql.conf is the copy of its source's.
	b.WriteString("echo \"include_if_exists = '" + pgOptsPath + "'\" >> \"$CONF/postgresql.conf\"\n")
	b.WriteString(`sed -i 's/^\(host.*ident\)/#\1/' "$CONF/pg_hba.conf"
cat >> "$CONF/pg_hba.conf" <<'DBLAUNCH_HBA'
# dblaunch
host all all 0.0.0.0/0 md5
host replication all 0.0.0.0/0 md5
host replication all 127.0.0.1/32 md5
host replication all ::1/128 md5
host all all 127.0.0.1/32 md5
host all all ::1/128 md5
DBLAUNCH_HBA
fi
`)
	// root runs psql as postgres without a password.
	esc := strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(pass)
	lines := []string{shellQuote("*:5432:*:" + escPgpass(user) + ":" + esc), shellQuote("*:5432:replication:" + escPgpass(user) + ":" + esc)}
	if user != "postgres" {
		// Subscriptions and tools that connect as postgres.
		lines = append(lines, shellQuote("*:5432:*:postgres:"+esc))
	}
	fmt.Fprintf(&b, "printf '%%s\\n' %s > /root/.pgpass\nchmod 600 /root/.pgpass\n", strings.Join(lines, " "))
	// The postgres OS user gets the same file, so pg_basebackup, pg_dump
	// and subscriptions authenticate without a password in the command.
	b.WriteString("h=$(getent passwd postgres | cut -d: -f6); cp /root/.pgpass \"$h/.pgpass\"; chown postgres: \"$h/.pgpass\"\n")
	fmt.Fprintf(&b, "grep -qs '^export PGUSER=' /root/.bash_profile || echo 'export PGUSER=%s PGHOST=127.0.0.1 PGDATABASE=postgres' >> /root/.bash_profile\n", user)
	b.WriteString("echo \"PATH=$BIN:\\$PATH\" > /etc/profile.d/dblaunch-postgresql.sh\n")
	if !start {
		return b.String()
	}
	b.WriteString(`systemctl enable --now "$SVC" >/dev/null 2>&1 || { systemctl status "$SVC" --no-pager -l | tail -20; exit 1; }
for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done
`)
	b.WriteString("pg $BIN/psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql <<'DBLAUNCH_SQL'\n")
	if user != "postgres" {
		// user= gets postgres's rights: replicas and tools connect as it.
		fmt.Fprintf(&b, "SELECT 'CREATE ROLE %s LOGIN SUPERUSER REPLICATION' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s)\\gexec\n",
			strings.ReplaceAll(pgIdent(user), "'", "''"), sqlString(user))
		fmt.Fprintf(&b, "ALTER USER postgres WITH PASSWORD %s;\n", sqlString(pass))
	}
	fmt.Fprintf(&b, "ALTER USER %s WITH PASSWORD %s;\nDBLAUNCH_SQL\n", pgIdent(user), sqlString(pass))
	return b.String()
}

func escPgpass(s string) string { return strings.NewReplacer(`\`, `\\`, `:`, `\:`).Replace(s) }

func pgIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// psql runs SQL as postgres on the local node over the socket.
func psql(sql string) string {
	return "pg $BIN/psql -X -q -t -A -v ON_ERROR_STOP=1 -h /var/run/postgresql <<'DBLAUNCH_SQL'\n" + sql + "\nDBLAUNCH_SQL\n"
}

func pgStreaming(ctx context.Context, x *Ctx, replica, src string, c *plan.Component, user, pass string) error {
	maj := pgMajor(c)
	if atLeast(maj, "9.6") {
		// A rerun (playbook) leaves a replica that already streams as it is.
		out, _ := x.Exec(ctx, replica, pgEnv(maj)+psql("SELECT status FROM pg_stat_wal_receiver"))
		if strings.TrimSpace(out) == "streaming" {
			return nil
		}
	}
	slot := "slot_" + replica
	// A physical slot keeps the WAL the replica needs. It reserves WAL at
	// once: a slot that reserves only when pg_basebackup starts streaming
	// was invalidated by a concurrent checkpoint (another replica's base
	// backup) in tests on PostgreSQL 17.
	reserve := ", true"
	if !atLeast(maj, "9.6") {
		reserve = "" // no immediately_reserve before 9.6
	}
	slotSQL := fmt.Sprintf("SELECT 1 FROM pg_create_physical_replication_slot('%s'%s) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '%s');", slot, reserve, slot)
	if _, err := x.Exec(ctx, src, pgEnv(maj)+psql(slotSQL)); err != nil {
		return err
	}
	// A throwaway replica does not need every copied file fsynced.
	noSync := ""
	if atLeast(maj, "10") {
		noSync = "--no-sync"
	}
	// Other steps restart the source (Kerberos, Barman, Coroot), and a
	// restart ends a base backup in progress with "terminating connection
	// due to administrator command". The backup starts again from scratch.
	script := pgEnv(maj) + fmt.Sprintf(`systemctl stop "$SVC" 2>/dev/null || true
for try in 1 2 3 4 5 6; do
  rm -rf "$DATA"/*
  err=$(pg $BIN/%s -h %s -U %s -D $DATA -S %s -X stream -R -c fast %s 2>&1 >/dev/null) && break
  [ $try = 6 ] && { echo "$err" >&2; exit 1; }
  sleep 5
done
systemctl enable --now "$SVC" >/dev/null 2>&1 || { systemctl status "$SVC" --no-pager -l | tail -20; exit 1; }
for i in $(seq 1 600); do pg $BIN/pg_isready -q -h /var/run/postgresql && break; sleep 0.05; done
`, pgBasebackup(c), src, user, slot, noSync)
	_, err := x.Exec(ctx, replica, script)
	return err
}

// pgBasebackup is the base backup tool: pg_tde's own for an encrypted
// replica, which can read and write encrypted WAL.
func pgBasebackup(c *plan.Component) string {
	if pgTDE(c) != "" {
		return "pg_tde_basebackup"
	}
	return "pg_basebackup"
}

// pgVerifyStreaming proves streaming replication: the replica is in
// recovery, the source lists it as streaming, and a database created on
// the source appears on the replica.
func pgVerifyStreaming(ctx context.Context, x *Ctx, replica, src string) error {
	maj := pgMajor(pgComponent(x.Node(src)))
	tbl := "dblaunch_verify_" + replica
	// A cascading replica's source is read-only: the write goes to the
	// primary at the top of the chain and passes through the source.
	top := pgChainTop(x, src)
	if _, err := x.Exec(ctx, top, pgEnv(maj)+psql("CREATE TABLE IF NOT EXISTS "+tbl+" (id int); INSERT INTO "+tbl+" VALUES (1);")); err != nil {
		return err
	}
	err := waitFor(ctx, 30*time.Second, 100*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, pgEnv(maj)+psql(
			"SELECT pg_is_in_recovery()::text || ' ' || (to_regclass('"+tbl+"') IS NOT NULL)::text;"))
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == "true true", "replica: " + strings.TrimSpace(out), nil
	})
	if _, derr := x.Exec(ctx, top, pgEnv(maj)+psql("DROP TABLE IF EXISTS "+tbl+";")); err == nil {
		err = derr
	}
	if err != nil {
		return err
	}
	out, err := x.Exec(ctx, src, pgEnv(maj)+psql("SELECT count(*) FROM pg_stat_replication WHERE state = 'streaming';"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "0" {
		return fmt.Errorf("%s lists no streaming replica", src)
	}
	return nil
}

// pgChainTop follows physical replicas up to the server that takes
// writes: node1 for node3 in node2 master=node1, node3 master=node2.
func pgChainTop(x *Ctx, node string) string {
	seen := map[string]bool{}
	for !seen[node] {
		seen[node] = true
		c := pgComponent(x.Node(node))
		if c == nil || c.Get("master") == "" || c.Get("wal") == "logical" || hasKeyword(x.Node(node), "patroni") {
			return node
		}
		node = c.Get("master")
	}
	return node
}

// pgLogical subscribes the node to a publication of every table of one
// database on the source (logical-db, default sbtest).
func pgLogical(ctx context.Context, x *Ctx, replica, src string, c *plan.Component, pass string) error {
	maj := pgMajor(c)
	db := c.Get("logical-db")
	if db == "" {
		db = "sbtest"
	}
	setup := fmt.Sprintf(`DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'sbtest') THEN
    CREATE ROLE sbtest LOGIN PASSWORD %s;
  END IF;
END $$;
SELECT 'CREATE DATABASE %s OWNER sbtest' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = '%s')\gexec
`, sqlString(pass), db, db)
	// verify writes to dblaunch_logical on the source and reads it here:
	// it exists before the schema is copied.
	pub := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS dblaunch_logical (id bigint PRIMARY KEY);
SELECT 'CREATE PUBLICATION %[1]s_publication FOR ALL TABLES' WHERE NOT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = '%[1]s_publication')\gexec
`, db)
	// The source may run another major (logical replication from 16 to
	// 17): its own binaries run there.
	srcEnv := pgEnv(pgMajor(pgComponent(x.Node(src))))
	if _, err := x.Exec(ctx, src, srcEnv+psql(setup)+psqlDB(db, pub)); err != nil {
		return err
	}
	sub := fmt.Sprintf(`SELECT 'CREATE SUBSCRIPTION %[1]s_%[2]s_subscription CONNECTION ''host=%[3]s port=5432 user=postgres dbname=%[1]s'' PUBLICATION %[1]s_publication' WHERE NOT EXISTS (SELECT 1 FROM pg_subscription WHERE subname = '%[1]s_%[2]s_subscription')\gexec
`, db, replica, src)
	script := pgEnv(maj) + psql(setup) +
		fmt.Sprintf("pg $BIN/pg_dump -s -h %s -U postgres %s | pg $BIN/psql -X -q -h /var/run/postgresql %s >/dev/null\n",
			src, db, db) +
		psqlDB(db, sub)
	_, err := x.Exec(ctx, replica, script)
	return err
}

func psqlDB(db, sql string) string {
	return "pg $BIN/psql -X -q -t -A -v ON_ERROR_STOP=1 -h /var/run/postgresql " + db + " <<'DBLAUNCH_SQL'\n" + sql + "\nDBLAUNCH_SQL\n"
}

// pgVerifyLogical proves the subscription: a worker runs, and a row
// inserted on the source appears on the subscriber.
func pgVerifyLogical(ctx context.Context, x *Ctx, replica, src string, c *plan.Component) error {
	maj := pgMajor(c)
	db := c.Get("logical-db")
	if db == "" {
		db = "sbtest"
	}
	out, err := x.Exec(ctx, replica, pgEnv(maj)+psqlDB(db, "SELECT count(*) FROM pg_stat_subscription WHERE pid IS NOT NULL;"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == "0" {
		return fmt.Errorf("%s: no subscription worker is running", replica)
	}
	srcEnv := pgEnv(pgMajor(pgComponent(x.Node(src))))
	id := fmt.Sprint(time.Now().UnixNano())
	if _, err := x.Exec(ctx, src, srcEnv+psqlDB(db, "INSERT INTO dblaunch_logical VALUES ("+id+");")); err != nil {
		return err
	}
	err = waitFor(ctx, 30*time.Second, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, replica, pgEnv(maj)+psqlDB(db, "SELECT count(*) FROM dblaunch_logical WHERE id = "+id+";"))
		if err != nil {
			return false, "", err
		}
		return strings.TrimSpace(out) == "1", "a row inserted on " + src + " has not reached " + replica, nil
	})
	if _, derr := x.Exec(ctx, src, srcEnv+psqlDB(db, "DELETE FROM dblaunch_logical WHERE id = "+id+";")); err == nil {
		err = derr
	}
	return err
}

func pgChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	if c.Get("start-db") == "0" && !hasKeyword(n, "patroni") {
		return nil
	}
	checks := []Check{{
		Name: "root runs psql without a password",
		Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, `bash -lc "psql -X -tAc 'SELECT 1'" >/dev/null`)
			return err
		},
	}}
	if c.Get("kerberos-server") != "" {
		checks = append(checks, kerberosPGCheck(x, n, c))
	}
	if c.Get("opts-file") != "" {
		checks = append(checks, Check{Name: "the server runs with the opts-file settings", Run: func(ctx context.Context) error {
			return pgVerifyOpts(ctx, x, n.Name, c)
		}})
	}
	if pgTDE(c) != "" {
		primary := c.Get("master") == "" || c.Get("wal") == "logical"
		checks = append(checks, Check{Name: "a tde_heap table is encrypted with pg_tde", Run: func(ctx context.Context) error {
			return pgTDEVerify(ctx, x, n.Name, c, primary)
		}})
	}
	src := c.Get("master")
	if src == "" || hasKeyword(n, "patroni") {
		return checks
	}
	if c.Get("wal") == "logical" {
		return append(checks, Check{Name: "subscribed to " + src + " and a row reaches it", Run: func(ctx context.Context) error {
			return pgVerifyLogical(ctx, x, n.Name, src, c)
		}})
	}
	return append(checks, Check{Name: "streams from " + src + " and a write reaches it", Run: func(ctx context.Context) error {
		return pgVerifyStreaming(ctx, x, n.Name, src)
	}})
}

// pgVerifyOpts proves each opts-file setting is what the server read and
// applied: the server's own view of its configuration files, where
// Patroni writes the same values into postgresql.conf.
func pgVerifyOpts(ctx context.Context, x *Ctx, node string, c *plan.Component) error {
	params, order, err := pgOptsParameters(c)
	if err != nil {
		return err
	}
	var bad []string
	for _, k := range order {
		out, err := x.Exec(ctx, node, pgEnv(pgMajor(c))+psql(fmt.Sprintf(
			"SELECT count(*) FROM pg_file_settings WHERE lower(name) = lower(%s) AND setting = %s AND applied AND error IS NULL;", sqlString(k), sqlString(params[k]))))
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) == "0" {
			bad = append(bad, k+" = "+params[k])
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("not applied: %s", strings.Join(bad, ", "))
	}
	return nil
}

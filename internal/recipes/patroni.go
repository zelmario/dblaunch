package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/catalog"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Patroni with etcd. As in anydbver's syntax, a patroni node without
// master= starts a cluster, patroni:master=X joins X's cluster, and
// patroni:standby=X starts a standby cluster that replicates from X.
// Every node of a cluster runs an etcd member; the members are known
// from the plan, so etcd starts as one static cluster instead of adding
// members one at a time. The node without master= bootstraps the
// cluster, so the leader is always the same node.
func init() {
	register("patroni", Recipe{Image: patroniImage, Steps: patroniSteps, Checks: patroniChecks})
}

// pgToolsRepo returns Percona's repository for a PostgreSQL major, which
// publishes Patroni, etcd, pgBackRest, pgBouncer and HAProxy builds for
// both PGDG and Percona servers.
func pgToolsRepo(maj string, o images.OS) (catalog.Repo, error) {
	const key = "https://repo.percona.com/yum/PERCONA-PACKAGING-KEY"
	if maj == "" {
		return catalog.Repo{}, fmt.Errorf("no PostgreSQL major version")
	}
	switch o.Family {
	case images.FamilyEL:
		return catalog.Repo{Kind: "rpm", Name: "ppg-" + maj + "-tools",
			BaseURL: fmt.Sprintf("https://repo.percona.com/ppg-%s/yum/release/%s/RPMS/$basearch/", maj, strings.TrimPrefix(o.Name, "el")),
			GPGKey:  key}, nil
	case images.FamilyDebian:
		return catalog.Repo{Kind: "deb", Name: "ppg-" + maj + "-tools",
			BaseURL: "https://repo.percona.com/ppg-" + maj + "/apt", Suite: o.Name, Comps: "main", GPGKey: key}, nil
	}
	return catalog.Repo{}, fmt.Errorf("Percona does not publish PostgreSQL tools for %s", o.Name)
}

func patroniImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	pg := componentOf(n, isPostgres)
	if pg == nil {
		return images.Install{}, fmt.Errorf("patroni needs pg or ppg on the same node")
	}
	repo, err := pgToolsRepo(pgMajor(pg), o)
	if err != nil {
		return images.Install{}, err
	}
	pkgs, repos := toolInstall(c, "percona-patroni")
	if o.Family == images.FamilyDebian {
		pkgs = append(pkgs, "etcd-server", "etcd-client")
	} else {
		pkgs = append(pkgs, "etcd")
	}
	post := []string{disableUnits("etcd", "patroni")}
	if o.Family == images.FamilyEL {
		post = append(post, patroniPythonFix)
	}
	// Older builds need python3-click and others from EPEL on EL9.
	return images.Install{Repo: repo, Repos: repos, Packages: pkgs, Post: post, EPEL: o.Family == images.FamilyEL}, nil
}

// patroniPythonFix makes an older Patroni build run on EL. Percona rebuilt
// several python3-* packages for Python 3.12 under the same names, so
// Patroni 4.0 (built for the OS's Python 3.6 on EL8) installs the new
// builds and fails ("The 'ydiff<1.5' distribution was not found"). Its
// package also does not require the etcd client it needs ("Available
// implementations: kubernetes"). Each python3-* dependency built for
// another Python is replaced with the newest build that has files for
// Patroni's Python, and python3-etcd is installed when missing. The image
// fails if patroni still does not run.
const patroniPythonFix = `PY=$(sed -n '1s/^#!//p' /usr/bin/patroni | cut -d' ' -f1); ` +
	`PV=$($PY -c 'import sys; print("python%d.%d" % sys.version_info[:2])'); ` +
	`for p in $(rpm -q --requires percona-patroni | grep -o '^python3-[A-Za-z0-9_.-]*' | sort -u); do ` +
	`rpm -q $p >/dev/null 2>&1 || continue; rpm -ql $p | grep -q "/$PV/" && continue; rpm -ql $p | grep -q '/python3[.][0-9]*/' || continue; ` +
	`s=${p#python3-}; ` +
	`for v in $(dnf -q list --showduplicates $p 2>/dev/null | awk -v p="$p." 'index($1, p) == 1 {print $2}' | sort -urV); do ` +
	`dnf -q repoquery -l "$p-$v" 2>/dev/null | grep -q "/$PV/" || continue; ` +
	`if rpm -q $s >/dev/null 2>&1; then dnf -y -q downgrade "$p-$v" "$s-$v" >/dev/null 2>&1 && break; fi; ` +
	`dnf -y -q downgrade "$p-$v" >/dev/null 2>&1 && break; done; done; ` +
	`$PY -c 'import etcd' 2>/dev/null || dnf -y -q install python3-etcd >/dev/null 2>&1 || true; ` +
	`patroni --version || { echo "patroni does not run: a Python dependency of this build is missing" >&2; exit 1; }`

// patroniCluster returns the root node of a node's Patroni cluster and
// its members in node order.
func patroniCluster(p *plan.Plan, name string) (root string, members []string) {
	parent := map[string]string{}
	for _, n := range p.Nodes {
		if c := patroniComponent(n); c != nil && c.Get("master") != "" {
			parent[n.Name] = c.Get("master")
		}
	}
	find := func(n string) string {
		seen := map[string]bool{}
		for parent[n] != "" && !seen[n] {
			seen[n] = true
			n = parent[n]
		}
		return n
	}
	root = find(name)
	for _, n := range p.Nodes {
		if patroniComponent(n) != nil && find(n.Name) == root {
			members = append(members, n.Name)
		}
	}
	sort.SliceStable(members, func(i, j int) bool { return nodeIndex(p, members[i]) < nodeIndex(p, members[j]) })
	return root, members
}

func patroniComponent(n *plan.Node) *plan.Component {
	return componentOf(n, func(kw string) bool { return kw == "patroni" })
}

func etcdConfig(n *plan.Node, cluster string, members []string, token string) string {
	var peers []string
	for _, m := range members {
		peers = append(peers, fmt.Sprintf("%s=http://%s:2380", m, m))
	}
	return fmt.Sprintf(`name: %[1]s
data-dir: /var/lib/etcd/%[2]s
listen-peer-urls: http://0.0.0.0:2380
listen-client-urls: http://0.0.0.0:2379
initial-advertise-peer-urls: http://%[1]s:2380
advertise-client-urls: http://%[1]s:2379
initial-cluster: %[3]s
initial-cluster-state: new
initial-cluster-token: %[4]s
`, n.Name, cluster, strings.Join(peers, ","), token)
}

// patroniScope returns the Patroni scope (cluster name) of a node's
// cluster, the same on every member: the first node's patroni cluster=,
// or its pg cluster= when patroni's is the default, so the scope and the
// cluster pmm-client reports agree.
func patroniScope(x *Ctx, node string) string {
	root, _ := patroniCluster(x.Plan, node)
	rn := x.Node(root)
	// plan already gave patroni pg's cluster= when only pg had one.
	if pc := patroniComponent(rn); pc != nil && pc.Get("cluster") != "" {
		return pc.Get("cluster")
	}
	return keywords.DefaultCluster
}

// patroniExternalSlots returns the physical slots that others create on
// the members of a cluster: plain pg replicas of a member (slot_nodeN)
// and Barman streaming from one. Patroni drops slots it does not know
// unless ignore_slots lists them.
func patroniExternalSlots(x *Ctx, members []string) []string {
	in := map[string]bool{}
	for _, m := range members {
		in[m] = true
	}
	var slots []string
	seen := map[string]bool{}
	for _, o := range x.Plan.Nodes {
		if pc := pgComponent(o); pc != nil && !hasKeyword(o, "patroni") && in[pc.Get("master")] && pc.Get("wal") != "logical" {
			slots = append(slots, "slot_"+o.Name)
		}
		if b := componentOf(o, func(kw string) bool { return kw == "barman" }); b != nil && in[b.Get("source")] && b.Get("method") == "streaming-only" && !seen["barman"] {
			seen["barman"] = true
			slots = append(slots, "barman")
		}
	}
	return slots
}

func patroniConfig(n *plan.Node, pg, c *plan.Component, scope string, members []string, archive string, logical bool, opts, slots []string) string {
	pass := pg.Get("password")
	walLevel := "replica"
	if logical {
		walLevel = "logical"
	}
	// opts-file settings go to both places: Patroni takes the settings it
	// keeps equal on every member (max_connections, wal_level...) from
	// the cluster configuration, and the others from the member's own.
	var dcsOpts, localOpts string
	optsPreload := false
	for _, o := range opts {
		if strings.HasPrefix(strings.ToLower(o), "shared_preload_libraries:") {
			optsPreload = true // merged with pg_tde by the caller
		}
		dcsOpts += "        " + o + "\n"
		localOpts += "    " + o + "\n"
	}
	var etcd []string
	for _, m := range members {
		etcd = append(etcd, m+":2379")
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	var standby string
	if s := c.Get("standby"); s != "" {
		standby = fmt.Sprintf("    standby_cluster:\n      host: %s\n      port: 5432\n      create_replica_methods: [basebackup]\n", s)
	}
	// A throwaway replica does not need every copied file fsynced, twice.
	maj := pgMajor(pg)
	syncParams, syncBackup := "", ""
	if atLeast(maj, "14") {
		syncParams = "    recovery_init_sync_method: syncfs\n"
	}
	if atLeast(maj, "10") {
		syncBackup = "    - no-sync\n"
	}
	if pgTDE(pg) != "" {
		// pg_tde from the first start, and its own tools to clone and
		// rewind encrypted members.
		if !optsPreload {
			syncParams = "    shared_preload_libraries: pg_tde\n" + syncParams
		}
		syncBackup += "  bin_name:\n    pg_basebackup: pg_tde_basebackup\n    pg_rewind: pg_tde_rewind\n"
	}
	// Logical slots belong to subscriptions, and the physical slots
	// listed belong to replicas and tools outside the cluster.
	ignore := "    ignore_slots:\n    - type: logical\n"
	for _, sl := range slots {
		ignore += "    - name: " + sl + "\n      type: physical\n"
	}
	return strings.NewReplacer("DBLAUNCH_IGNORE_SLOTS", ignore, "DBLAUNCH_SYNC_PARAMS", syncParams, "DBLAUNCH_SYNC_BASEBACKUP", syncBackup,
		"DBLAUNCH_WAL_LEVEL", walLevel, "DBLAUNCH_DCS_OPTS", dcsOpts, "DBLAUNCH_LOCAL_OPTS", localOpts).Replace(fmt.Sprintf(`scope: %[1]s
name: %[2]s
restapi:
  listen: 0.0.0.0:8008
  connect_address: %[2]s:8008
etcd3:
  hosts: %[3]s
bootstrap:
  dcs:
    ttl: 30
    loop_wait: 10
    retry_timeout: 10
    maximum_lag_on_failover: 1048576
DBLAUNCH_IGNORE_SLOTS%[6]s    postgresql:
      use_pg_rewind: true
      use_slots: true
      parameters:
        wal_level: DBLAUNCH_WAL_LEVEL
        hot_standby: "on"
        max_wal_senders: 10
        max_replication_slots: 10
        wal_log_hints: "on"
        archive_mode: "on"
        archive_timeout: 600s
        archive_command: %[5]s
DBLAUNCH_DCS_OPTS  initdb:
    - encoding: UTF8
    - data-checksums
    - no-sync
postgresql:
  # Patroni writes pg_hba.conf from this list at every start and reload:
  # Kerberos and LDAP add their lines here. Replication is open to every
  # user with md5, as on a server without Patroni, so plain replicas and
  # Barman connect too.
  pg_hba:
    - local all all peer
    - host replication all 127.0.0.1/32 md5
    - host replication all 0.0.0.0/0 md5
    - host all all 127.0.0.1/32 md5
    - host all all 0.0.0.0/0 md5
  listen: 0.0.0.0:5432
  connect_address: %[2]s:5432
  data_dir: DBLAUNCH_DATA
  bin_dir: DBLAUNCH_BIN
  pgpass: /tmp/pgpass0
  authentication:
    superuser:
      username: postgres
      password: %[4]s
    replication:
      username: replicator
      password: %[4]s
  parameters:
    unix_socket_directories: /var/run/postgresql
DBLAUNCH_LOCAL_OPTSDBLAUNCH_SYNC_PARAMS  basebackup:
    - checkpoint: fast
DBLAUNCH_SYNC_BASEBACKUPwatchdog:
  mode: "off"
tags:
  nofailover: false
  noloadbalance: false
  clonefrom: false
  nosync: false
`, scope, n.Name, strings.Join(etcd, ","), q(pass), q(archive), standby))
}

func patroniSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pg := componentOf(n, isPostgres)
	if pg == nil {
		g.Add(engine.Step{ID: StepID(n.Name, c.Keyword, "configure"), Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("patroni needs pg or ppg on %s", n.Name) }})
		return
	}
	root, members := patroniCluster(x.Plan, n.Name)
	scope := patroniScope(x, n.Name)
	etcd := StepID(n.Name, c.Keyword, "etcd")
	g.Add(engine.Step{
		ID: etcd, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error {
			token := x.Scope.Namespace + "-" + scope + "-" + root
			_, err := x.Exec(ctx, n.Name, etcdScript(n, scope, members, token))
			return err
		},
	})
	start := StepID(n.Name, c.Keyword, "start")
	deps := []string{etcd, StepID(n.Name, pg.Keyword, "configure")}
	// Every etcd member of the cluster must be started for a quorum.
	for _, m := range members {
		if m != n.Name {
			deps = append(deps, StepID(m, c.Keyword, "etcd"))
		}
	}
	if root != n.Name {
		// Replicas clone the leader once it runs, and once its pg_tde keys
		// exist when it encrypts.
		deps = append(deps, StepID(root, c.Keyword, "start"))
		if pgHasTDEStep(x, root) {
			deps = append(deps, StepID(root, componentOf(x.Node(root), isPostgres).Keyword, "tde"))
		}
	} else if s := c.Get("standby"); s != "" {
		// A standby cluster copies a running primary cluster, and its
		// pg_tde keys once they exist.
		if sp := pgComponent(x.Node(s)); sp != nil {
			deps = append(deps, pgReadyStep(x, s))
			if pgHasTDEStep(x, s) {
				deps = append(deps, StepID(s, sp.Keyword, "tde"))
			}
		}
	}
	g.Add(engine.Step{
		ID: start, Node: n.Name, Deps: deps, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			archive := `mkdir -p "$HOME/archived" && test ! -f "$HOME/archived/%f" && cp %p "$HOME/archived/%f"`
			if hasKeyword(n, "pgbackrest") {
				archive = "pgbackrest --stanza=db archive-push %p"
			}
			if root != n.Name && c.Get("standby") == "" {
				// The leader creates a member's slot only in its next HA
				// loop, up to loop_wait (10 s) later. Patroni names the slot
				// after the member, so it adopts one made now.
				slot := strings.NewReplacer("-", "_", ".", "_").Replace(n.Name)
				if _, err := x.Exec(ctx, root, pgEnv(pgMajor(pg))+psql(fmt.Sprintf(
					"SELECT 1 FROM pg_create_physical_replication_slot('%s', true) WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = '%s');", slot, slot))); err != nil {
					return err
				}
			}
			if root != n.Name && pgTDE(pg) != "" {
				if err := pgTDECopyKeys(ctx, x, root, n.Name, pg); err != nil {
					return err
				}
			}
			if s := c.Get("standby"); s != "" && root == n.Name {
				if err := patroniStandbySource(ctx, x, s, n.Name, pg); err != nil {
					return err
				}
			}
			// shared_preload_libraries from opts-file keeps pg_tde.
			params, order, err := pgOptsMerged(pg, pgTDEConf(pg))
			if err != nil {
				return err
			}
			var opts []string
			for _, k := range order {
				b, _ := json.Marshal(params[k])
				opts = append(opts, k+": "+string(b))
			}
			if _, err := x.Exec(ctx, n.Name, patroniStartScript(n, pg, c, scope, members, archive, pgLogicalWAL(x, n, pg), opts, patroniExternalSlots(x, members))); err != nil {
				return err
			}
			if err := patroniWait(ctx, x, n.Name, c.Get("standby") != ""); err != nil {
				return err
			}
			if user := pg.Get("user"); root == n.Name && c.Get("standby") == "" && user != "" && user != "postgres" {
				// user= gets postgres's rights, as on a server without
				// Patroni; the members get the role by replication.
				leader, err := patroniLeader(ctx, x, n.Name)
				if err != nil {
					return err
				}
				_, err = x.Exec(ctx, leader, pgEnv(pgMajor(pg))+psql(fmt.Sprintf(
					"SELECT 'CREATE ROLE %s LOGIN SUPERUSER REPLICATION' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s)\\gexec\nALTER ROLE %s WITH PASSWORD %s;",
					strings.ReplaceAll(pgIdent(user), "'", "''"), sqlString(user), pgIdent(user), sqlString(pg.Get("password")))))
				return err
			}
			return nil
		},
	})
	vdeps := []string{start}
	if root == n.Name {
		// The leader lists every member once they all run.
		for _, m := range members {
			if m != n.Name {
				vdeps = append(vdeps, StepID(m, c.Keyword, "start"))
			}
		}
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: vdeps, Timeout: 2 * time.Minute,
		Run: func(ctx context.Context) error { return patroniVerify(ctx, x, n.Name, root, len(members)) },
	})
}

// patroniStandbySource prepares the source of a standby cluster. The
// standby leader connects as Patroni's replication user, replicator,
// which only a Patroni source has: a plain pg source gets the role, with
// the standby's password. A source that encrypts with pg_tde hands its
// keys over, so the standby can read the copy.
func patroniStandbySource(ctx context.Context, x *Ctx, src, node string, pg *plan.Component) error {
	sp := pgComponent(x.Node(src))
	if sp == nil {
		return fmt.Errorf("standby=%s: %s runs no PostgreSQL server", src, src)
	}
	if pgTDE(sp) != "" && pgTDE(pg) == "" {
		return fmt.Errorf("%s encrypts with pg_tde: add tde to the standby cluster too, so it can read the copy", src)
	}
	if pgTDE(pg) != "" {
		if err := pgTDECopyKeys(ctx, x, src, node, pg); err != nil {
			return err
		}
	}
	if hasKeyword(x.Node(src), "patroni") {
		return nil
	}
	_, err := x.Exec(ctx, src, pgEnv(pgMajor(sp))+psql(fmt.Sprintf(
		"SELECT 'CREATE ROLE replicator LOGIN REPLICATION PASSWORD ' || quote_literal(%s) WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'replicator')\\gexec",
		sqlString(pg.Get("password")))))
	return err
}

func etcdScript(n *plan.Node, cluster string, members []string, token string) string {
	return fmt.Sprintf(`mkdir -p /etc/etcd /var/lib/etcd
cat > /etc/etcd/etcd.conf.yaml <<'DBLAUNCH_ETCD'
%s
DBLAUNCH_ETCD
u=root; getent passwd etcd >/dev/null && u=etcd
chown -R $u /var/lib/etcd
cat > /etc/systemd/system/etcd.service <<DBLAUNCH_UNIT
[Unit]
Description=etcd for Patroni (dblaunch)
After=network-online.target
[Service]
Type=notify
User=$u
ExecStart=$(command -v etcd) --config-file /etc/etcd/etcd.conf.yaml
Restart=on-failure
LimitNOFILE=65536
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
systemctl daemon-reload
# The first member waits for a quorum: do not block on it.
systemctl enable etcd >/dev/null 2>&1
systemctl start --no-block etcd
echo 'export ETCDCTL_API=3 ETCDCTL_ENDPOINTS=%s' > /etc/profile.d/dblaunch-etcd.sh
`, etcdConfig(n, cluster, members, token), etcdEndpoints(members))
}

func etcdEndpoints(members []string) string {
	var e []string
	for _, m := range members {
		e = append(e, "http://"+m+":2379")
	}
	return strings.Join(e, ",")
}

func patroniStartScript(n *plan.Node, pg, c *plan.Component, scope string, members []string, archive string, logical bool, opts, slots []string) string {
	var b strings.Builder
	b.WriteString(pgEnv(pgMajor(pg)))
	// A rerun (playbook) must not wipe a member that runs: the script
	// below starts from an empty data directory.
	b.WriteString("if systemctl is-active --quiet patroni && curl -m 15 -sf -o /dev/null http://127.0.0.1:8008/health; then exit 0; fi\n")
	fmt.Fprintf(&b, `export ETCDCTL_API=3
ok=0
for i in $(seq 1 600); do etcdctl --endpoints=http://127.0.0.1:2379 endpoint health >/dev/null 2>&1 && { ok=1; break; }; sleep 0.1; done
[ $ok = 1 ] || { echo "etcd is not healthy"; journalctl -u etcd --no-pager | tail -15; exit 1; }
mkdir -p /etc/patroni
cat > /etc/patroni/patroni.yml <<'DBLAUNCH_PATRONI'
%s
DBLAUNCH_PATRONI
sed -i -e "s#DBLAUNCH_DATA#$DATA#" -e "s#DBLAUNCH_BIN#$BIN#" /etc/patroni/patroni.yml
chown -R postgres: /etc/patroni; chmod 600 /etc/patroni/patroni.yml
# Patroni creates the cluster: start from an empty data directory.
systemctl stop "$SVC" 2>/dev/null || true
rm -rf "$DATA"; mkdir -p "$DATA"; chown postgres: "$DATA"; chmod 700 "$DATA"
cat > /etc/systemd/system/patroni.service <<DBLAUNCH_UNIT
[Unit]
Description=Patroni (dblaunch)
After=network-online.target etcd.service
[Service]
Type=simple
User=postgres
Group=postgres
ExecStart=$(command -v patroni) /etc/patroni/patroni.yml
ExecReload=/bin/kill -HUP \$MAINPID
KillMode=process
TimeoutSec=30
Restart=on-failure
[Install]
WantedBy=multi-user.target
DBLAUNCH_UNIT
echo 'export PATRONICTL_CONFIG_FILE=/etc/patroni/patroni.yml' > /etc/profile.d/dblaunch-patroni.sh
grep -qs PATRONICTL_CONFIG_FILE /root/.bash_profile || echo 'export PATRONICTL_CONFIG_FILE=/etc/patroni/patroni.yml' >> /root/.bash_profile
systemctl daemon-reload
systemctl enable --now patroni >/dev/null 2>&1 || { journalctl -u patroni --no-pager | tail -20; exit 1; }
`, patroniConfig(n, pg, c, scope, members, archive, logical, opts, slots))
	return b.String()
}

type patroniMember struct {
	Member string `json:"Member"`
	Role   string `json:"Role"`
	State  string `json:"State"`
}

func patroniList(ctx context.Context, x *Ctx, node string) ([]patroniMember, error) {
	out, err := x.Exec(ctx, node, "patronictl -c /etc/patroni/patroni.yml list -f json 2>/dev/null")
	if err != nil {
		return nil, err
	}
	var m []patroniMember
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &m); err != nil {
		return nil, fmt.Errorf("patronictl list: %v: %q", err, out)
	}
	return m, nil
}

// patroniWait waits until the node's Patroni runs it as the leader, or
// as a replica that streams. It asks the local REST API, which answers
// at once; the cluster view in etcd only changes every loop_wait.
//
// Any member may lead: after a failover, a rerun (playbook) finds the
// node the plan started the cluster on running as a replica, and that is
// a healthy member, not one to wait for.
func patroniWait(ctx context.Context, x *Ctx, node string, standby bool) error {
	return waitFor(ctx, 4*time.Minute, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
		out, err := x.Exec(ctx, node, "curl -m 15 -s http://127.0.0.1:8008/patroni || true")
		if err != nil {
			return false, err.Error(), nil
		}
		var st struct {
			State            string `json:"state"`
			Role             string `json:"role"`
			ReplicationState string `json:"replication_state"`
		}
		if json.Unmarshal([]byte(out), &st) != nil {
			return false, "Patroni REST API: " + strings.TrimSpace(out), nil
		}
		switch {
		case st.State != "running":
		case !standby && (st.Role == "master" || st.Role == "primary"):
			return true, "", nil
		case standby && st.Role == "standby_leader":
			return true, "", nil
		case st.Role == "replica" && st.ReplicationState == "streaming":
			return true, "", nil
		}
		return false, fmt.Sprintf("%s: state %s, role %s, replication %s", node, st.State, st.Role, st.ReplicationState), nil
	})
}

// patroniVerify proves the cluster has its members and that a write on
// the leader reaches this node.
func patroniVerify(ctx context.Context, x *Ctx, node, root string, size int) error {
	ms, err := patroniList(ctx, x, node)
	if err != nil {
		return err
	}
	if len(ms) != size {
		return fmt.Errorf("patronictl list shows %d members, want %d", len(ms), size)
	}
	// After a failover the leader is another node than the one the plan
	// started the cluster on: a replica streams from the current leader.
	leader := patroniLeaderOf(ms)
	if leader == "" {
		return fmt.Errorf("patronictl list shows no leader")
	}
	if x.Node(leader) == nil {
		return fmt.Errorf("the Patroni leader %s is not a node of this deploy", leader)
	}
	if node != leader {
		return pgVerifyStreaming(ctx, x, node, leader)
	}
	if s := patroniComponent(x.Node(root)).Get("standby"); s != "" {
		// A standby leader is in recovery and follows its source: a
		// write on the source's writer reaches it.
		return pgVerifyStreaming(ctx, x, node, s)
	}
	return nil
}

// patroniConfScript adds a pg_hba line and parameters to the member's
// patroni.yml and reloads Patroni, which rewrites pg_hba.conf and reloads
// PostgreSQL. Patroni owns pg_hba.conf and postgresql.conf: an edit made
// to them directly is lost when it next writes them. It waits until
// pg_hba.conf has the line. params are "name: value" YAML lines. It runs
// after pgEnv.
func patroniConfScript(hba string, params []string) string {
	var b strings.Builder
	b.WriteString(`P=/etc/patroni/patroni.yml
[ -f "$P" ] || { echo "$P is missing"; exit 1; }
exec 9>/etc/patroni/.dblaunch.lock; flock 9
changed=0
t=$(mktemp)
`)
	if hba != "" {
		item := "    - " + yamlQuote(hba)
		fmt.Fprintf(&b, `if ! grep -qxF -- %[1]s "$P"; then
  grep -q '^  pg_hba:$' "$P" || { echo "$P has no postgresql.pg_hba list: deploy the cluster again"; exit 1; }
  printf '%%s\n' %[1]s > "$t"; sed -i "/^  pg_hba:\$/r $t" "$P"; changed=1
fi
`, shellQuote(item))
	}
	for _, p := range params {
		name, _, _ := strings.Cut(p, ":")
		fmt.Fprintf(&b, `if ! grep -q %[1]s "$P"; then
  printf '%%s\n' %[2]s > "$t"; sed -i "/^  parameters:\$/r $t" "$P"; changed=1
fi
`, shellQuote("^    "+name+":"), shellQuote("    "+p))
	}
	// Patroni runs as postgres and rereads the file on reload: sed -i
	// writes a new file, which must stay postgres's.
	b.WriteString(`rm -f "$t"
chown postgres: "$P"; chmod 600 "$P"
if [ $changed = 1 ]; then systemctl reload patroni; fi
`)
	if hba != "" {
		fmt.Fprintf(&b, `for i in $(seq 1 300); do grep -qxF -- %s "$DATA/pg_hba.conf" && break; sleep 0.1; done
grep -qxF -- %s "$DATA/pg_hba.conf" || { echo "Patroni did not write the line to pg_hba.conf"; exit 1; }
# Patroni reloads PostgreSQL after writing the file: reload again, so the
# line is in force when this step ends.
pg $BIN/psql -X -q -h /var/run/postgresql -c 'SELECT pg_reload_conf()' >/dev/null
`, shellQuote(hba), shellQuote(hba))
	}
	return b.String()
}

// patroniLeaderOf returns the member that leads the cluster, primary or
// standby leader.
func patroniLeaderOf(ms []patroniMember) string {
	for _, m := range ms {
		if m.Role == "Leader" || m.Role == "Standby Leader" {
			return m.Member
		}
	}
	return ""
}

// patroniLeader asks the Patroni of node which member leads its cluster.
func patroniLeader(ctx context.Context, x *Ctx, node string) (string, error) {
	ms, err := patroniList(ctx, x, node)
	if err != nil {
		return "", err
	}
	if l := patroniLeaderOf(ms); l != "" {
		return l, nil
	}
	return "", fmt.Errorf("patronictl list shows no leader")
}

func patroniChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	root, members := patroniCluster(x.Plan, n.Name)
	return []Check{
		{Name: "etcd member is healthy", Run: func(ctx context.Context) error {
			_, err := x.Exec(ctx, n.Name, "ETCDCTL_API=3 etcdctl --endpoints=http://127.0.0.1:2379 endpoint health >/dev/null")
			return err
		}},
		{Name: fmt.Sprintf("patronictl lists %d members", len(members)), Run: func(ctx context.Context) error {
			return patroniVerify(ctx, x, n.Name, root, len(members))
		}},
	}
}

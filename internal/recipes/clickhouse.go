package recipes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// ClickHouse, on OS nodes and from its image. As in anydbver: nodes that
// name the same master= (or are that node) form one cluster (cluster=,
// default cluster1), shard= puts a node in a shard (default 1), the
// master and the next two members run ClickHouse Keeper, and every node
// gets the macros cluster, shard and replica (its node name), so
// ON CLUSTER DDL and ReplicatedMergeTree work at once. The default user
// has the default password, and root runs clickhouse-client without one.
func init() {
	register("clickhouse", Recipe{Image: chImage, Steps: chSteps, Checks: chChecks})
	registerFast("clickhouse", FastRecipe{Image: "clickhouse/clickhouse-server", Run: chFastRun, Steps: chSteps, Checks: chChecks})
}

func isClickHouse(kw string) bool { return kw == "clickhouse" }

func chImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	r := c.Release
	if r == nil {
		return images.Install{}, fmt.Errorf("%s: no release resolved", c.Keyword)
	}
	repo := r.Repo
	if repo.Kind == "rpm" {
		// The key signs the repository metadata (repo_gpgcheck), not the
		// packages, which are unsigned: a package check always fails.
		repo.GPGKey = ""
	}
	return images.Install{Repo: repo, Packages: r.Packages,
		Post: []string{"systemctl disable clickhouse-server 2>/dev/null || true"}}, nil
}

type chMember struct {
	Name  string
	Shard int
}

// chTopology returns the cluster a node belongs to: its root, members in
// node order, and the keeper nodes.
func chTopology(x *Ctx, name string) (root string, members []chMember, keepers []string) {
	rootOf := func(n string) string {
		seen := map[string]bool{}
		for !seen[n] {
			seen[n] = true
			c := componentOf(x.Node(n), isClickHouse)
			if c == nil || c.Get("master") == "" {
				return n
			}
			n = c.Get("master")
		}
		return n
	}
	root = rootOf(name)
	for _, n := range x.Plan.Nodes {
		c := componentOf(n, isClickHouse)
		if c == nil || rootOf(n.Name) != root {
			continue
		}
		s, err := strconv.Atoi(c.Get("shard"))
		if err != nil || s < 1 {
			s = 1
		}
		members = append(members, chMember{Name: n.Name, Shard: s})
	}
	sort.SliceStable(members, func(i, j int) bool {
		return nodeIndex(x.Plan, members[i].Name) < nodeIndex(x.Plan, members[j].Name)
	})
	keepers = []string{root}
	for _, m := range members {
		if len(members) >= 3 && len(keepers) < 3 && m.Name != root {
			keepers = append(keepers, m.Name)
		}
	}
	return root, members, keepers
}

// chShards groups members by shard number, in shard order.
func chShards(members []chMember) [][]string {
	by := map[int][]string{}
	var nums []int
	for _, m := range members {
		if _, ok := by[m.Shard]; !ok {
			nums = append(nums, m.Shard)
		}
		by[m.Shard] = append(by[m.Shard], m.Name)
	}
	sort.Ints(nums)
	var out [][]string
	for _, s := range nums {
		out = append(out, by[s])
	}
	return out
}

func chUser(c *plan.Component) string {
	if u := c.Get("user"); u != "" {
		return u
	}
	return "default"
}

func chConfigXML(x *Ctx, n *plan.Node, c *plan.Component) string {
	e := html.EscapeString
	_, members, keepers := chTopology(x, n.Name)
	shard := 1
	for _, m := range members {
		if m.Name == n.Name {
			shard = m.Shard
		}
	}
	cluster := e(c.Get("cluster"))
	var b strings.Builder
	b.WriteString("<clickhouse>\n  <listen_host>0.0.0.0</listen_host>\n  <listen_host>::</listen_host>\n  <listen_try>1</listen_try>\n")
	fmt.Fprintf(&b, "  <interserver_http_host>%s</interserver_http_host>\n", n.Name)
	fmt.Fprintf(&b, "  <macros>\n    <cluster>%s</cluster>\n    <shard>%d</shard>\n    <replica>%s</replica>\n  </macros>\n", cluster, shard, n.Name)
	for i, k := range keepers {
		if k != n.Name {
			continue
		}
		fmt.Fprintf(&b, "  <keeper_server>\n    <tcp_port>9181</tcp_port>\n    <server_id>%d</server_id>\n", i+1)
		b.WriteString("    <log_storage_path>/var/lib/clickhouse/coordination/log</log_storage_path>\n")
		b.WriteString("    <snapshot_storage_path>/var/lib/clickhouse/coordination/snapshots</snapshot_storage_path>\n")
		b.WriteString("    <coordination_settings>\n      <operation_timeout_ms>10000</operation_timeout_ms>\n      <session_timeout_ms>30000</session_timeout_ms>\n    </coordination_settings>\n")
		b.WriteString("    <raft_configuration>\n")
		for j, kk := range keepers {
			fmt.Fprintf(&b, "      <server><id>%d</id><hostname>%s</hostname><port>9234</port></server>\n", j+1, kk)
		}
		b.WriteString("    </raft_configuration>\n  </keeper_server>\n")
	}
	b.WriteString("  <zookeeper>\n")
	for _, k := range keepers {
		fmt.Fprintf(&b, "    <node><host>%s</host><port>9181</port></node>\n", k)
	}
	b.WriteString("  </zookeeper>\n")
	fmt.Fprintf(&b, "  <remote_servers>\n    <%s>\n", cluster)
	for _, s := range chShards(members) {
		b.WriteString("      <shard>\n        <internal_replication>true</internal_replication>\n")
		for _, h := range s {
			fmt.Fprintf(&b, "        <replica><host>%s</host><port>9000</port><user>%s</user><password>%s</password></replica>\n",
				h, e(chUser(c)), e(c.Get("password")))
		}
		b.WriteString("      </shard>\n")
	}
	fmt.Fprintf(&b, "    </%s>\n  </remote_servers>\n</clickhouse>\n", cluster)
	return b.String()
}

func chUsersXML(c *plan.Component) string {
	sum := sha256.Sum256([]byte(c.Get("password")))
	h := hex.EncodeToString(sum[:])
	var b strings.Builder
	b.WriteString("<clickhouse>\n  <users>\n")
	fmt.Fprintf(&b, "    <default>\n      <password remove=\"remove\"/>\n      <password_sha256_hex>%s</password_sha256_hex>\n      <access_management>1</access_management>\n    </default>\n", h)
	if u := c.Get("user"); u != "" && u != "default" {
		u = html.EscapeString(u)
		fmt.Fprintf(&b, "    <%[1]s>\n      <password_sha256_hex>%[2]s</password_sha256_hex>\n      <networks><ip>::/0</ip></networks>\n      <profile>default</profile>\n      <quota>default</quota>\n      <access_management>1</access_management>\n    </%[1]s>\n", u, h)
	}
	b.WriteString("  </users>\n</clickhouse>\n")
	return b.String()
}

// chFilesScript writes the server and client configuration files.
func chFilesScript(x *Ctx, n *plan.Node, c *plan.Component) string {
	client := fmt.Sprintf("<config>\n  <user>%s</user>\n  <password>%s</password>\n</config>\n",
		html.EscapeString(chUser(c)), html.EscapeString(c.Get("password")))
	return fmt.Sprintf(`mkdir -p /etc/clickhouse-server/config.d /etc/clickhouse-server/users.d /root/.clickhouse-client
printf '%%s' %s > /etc/clickhouse-server/config.d/dblaunch.xml
printf '%%s' %s > /etc/clickhouse-server/users.d/dblaunch.xml
rm -f /etc/clickhouse-server/users.d/default-password.xml
chmod 640 /etc/clickhouse-server/config.d/dblaunch.xml /etc/clickhouse-server/users.d/dblaunch.xml
chown clickhouse: /etc/clickhouse-server/config.d/dblaunch.xml /etc/clickhouse-server/users.d/dblaunch.xml 2>/dev/null || true
chmod 700 /root/.clickhouse-client
printf '%%s' %s > /root/.clickhouse-client/config.xml
chmod 600 /root/.clickhouse-client/config.xml
`, shellQuote(chConfigXML(x, n, c)), shellQuote(chUsersXML(c)), shellQuote(client))
}

func chFastRun(x *Ctx, n *plan.Node, c *plan.Component) (env, args, cmd []string) {
	// The image's own user setup would add a second password to default.
	env = []string{"CLICKHOUSE_SKIP_USER_SETUP=1"}
	args = []string{"--ulimit", "nofile=262144:262144", "--entrypoint", "/bin/sh"}
	return env, args, []string{"-c", "set -e\n" + chFilesScript(x, n, c) + "exec /entrypoint.sh \"$@\"\n"}
}

func chSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	root, members, _ := chTopology(x, n.Name)
	configure := StepID(n.Name, c.Keyword, "configure")
	image := n.Provider == plan.ProviderImage
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)}, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			script := ""
			if !image {
				script = chFilesScript(x, n, c) +
					"systemctl enable --now clickhouse-server >/dev/null 2>&1 || { journalctl -u clickhouse-server --no-pager | tail -20; exit 1; }\n"
			}
			script += `for i in $(seq 1 1200); do clickhouse-client -q 'SELECT 1' >/dev/null 2>&1 && exit 0; sleep 0.1; done
echo "ClickHouse does not answer"; clickhouse-client -q 'SELECT 1' 2>&1 | tail -3; exit 1
`
			_, err := x.Exec(ctx, n.Name, script)
			return err
		},
	})
	// Keeper needs a quorum of its members: wait once every member runs.
	var deps []string
	for _, m := range members {
		deps = append(deps, StepID(m.Name, c.Keyword, "configure"))
	}
	keeper := StepID(n.Name, c.Keyword, "keeper")
	g.Add(engine.Step{
		ID: keeper, Node: n.Name, Deps: deps, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error {
			return waitFor(ctx, 2*time.Minute, 300*time.Millisecond, func(ctx context.Context) (bool, string, error) {
				out, err := x.Exec(ctx, n.Name, `clickhouse-client -q "SELECT count() FROM system.zookeeper WHERE path = '/'" 2>&1 || true`)
				if err != nil {
					return false, "", err
				}
				_, perr := strconv.Atoi(strings.TrimSpace(out))
				return perr == nil, "keeper: " + lastLineOf(out), nil
			})
		},
	})
	if root != n.Name || len(members) < 2 {
		return
	}
	var keepers []string
	for _, m := range members {
		keepers = append(keepers, StepID(m.Name, c.Keyword, "keeper"))
	}
	g.Add(engine.Step{
		ID: StepID(n.Name, c.Keyword, "verify"), Node: n.Name, Deps: keepers, Timeout: 3 * time.Minute,
		Run: func(ctx context.Context) error { return chVerifyCluster(ctx, x, n.Name, c, members) },
	})
}

func lastLineOf(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

// chVerifyCluster proves replication and sharding: one row inserted on
// the first node of each shard reaches every replica of that shard, and
// a Distributed table on the root counts one row per shard.
func chVerifyCluster(ctx context.Context, x *Ctx, root string, c *plan.Component, members []chMember) error {
	cl := "`" + strings.ReplaceAll(c.Get("cluster"), "`", "") + "`"
	q := func(node, sql string) (string, error) {
		return x.Exec(ctx, node, "clickhouse-client --multiquery <<'DBLAUNCH_SQL'\n"+sql+"\nDBLAUNCH_SQL\n")
	}
	if _, err := q(root, fmt.Sprintf(`DROP DATABASE IF EXISTS dblaunch_verify ON CLUSTER %[1]s SYNC;
CREATE DATABASE dblaunch_verify ON CLUSTER %[1]s;
CREATE TABLE dblaunch_verify.t ON CLUSTER %[1]s (n UInt32, h String)
  ENGINE = ReplicatedMergeTree('/clickhouse/tables/{shard}/dblaunch_verify/t', '{replica}') ORDER BY n;
CREATE TABLE dblaunch_verify.d ON CLUSTER %[1]s AS dblaunch_verify.t
  ENGINE = Distributed(%[1]s, dblaunch_verify, t, rand());`, cl)); err != nil {
		return err
	}
	shards := chShards(members)
	for _, s := range shards {
		if _, err := q(s[0], fmt.Sprintf("INSERT INTO dblaunch_verify.t VALUES (1, '%s');", s[0])); err != nil {
			return err
		}
	}
	for _, s := range shards {
		for _, h := range s {
			err := waitFor(ctx, time.Minute, 200*time.Millisecond, func(ctx context.Context) (bool, string, error) {
				out, err := q(h, "SELECT count() FROM dblaunch_verify.t;")
				if err != nil {
					return false, "", err
				}
				return strings.TrimSpace(out) == "1", fmt.Sprintf("%s has %s rows, want 1 from %s", h, strings.TrimSpace(out), s[0]), nil
			})
			if err != nil {
				return err
			}
		}
	}
	out, err := q(root, "SELECT count() FROM dblaunch_verify.d;")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != fmt.Sprint(len(shards)) {
		return fmt.Errorf("the Distributed table counts %s rows, want %d (one per shard)", strings.TrimSpace(out), len(shards))
	}
	_, err = q(root, fmt.Sprintf("DROP DATABASE IF EXISTS dblaunch_verify ON CLUSTER %s SYNC;", cl))
	return err
}

func chChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	root, members, _ := chTopology(x, n.Name)
	checks := []Check{{Name: "root runs clickhouse-client without a password", Run: func(ctx context.Context) error {
		_, err := x.Exec(ctx, n.Name, "clickhouse-client -q 'SELECT 1' >/dev/null")
		return err
	}}}
	if root == n.Name && len(members) > 1 {
		checks = append(checks, Check{Name: fmt.Sprintf("replicated and distributed writes across %d nodes", len(members)),
			Run: func(ctx context.Context) error { return chVerifyCluster(ctx, x, n.Name, c, members) }})
	}
	return checks
}

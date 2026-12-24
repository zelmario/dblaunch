package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// pgBackRest, stanza "db" as in anydbver. The repository is a local path
// (repo=, default /var/lib/pgbackrest) or a MinIO bucket (s3=nodeN). The
// node without master= creates the stanza; with Patroni it does so once
// Patroni runs the leader there.
func init() {
	register("pgbackrest", Recipe{Image: pgbackrestImage, Steps: pgbackrestSteps, Checks: pgbackrestChecks})
}

func pgbackrestImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	pg := componentOf(n, isPostgres)
	if pg == nil {
		return images.Install{}, fmt.Errorf("pgbackrest needs pg or ppg on the same node")
	}
	repo, err := pgToolsRepo(pgMajor(pg), o)
	if err != nil {
		return images.Install{}, err
	}
	pkgs, repos := toolInstall(c, "percona-pgbackrest")
	return images.Install{Repo: repo, Repos: repos, Packages: pkgs, EPEL: true}, nil
}

func pgbackrestConfig(x *Ctx, c *plan.Component, t *minioTarget) string {
	var b strings.Builder
	b.WriteString("[global]\n")
	if t != nil {
		fmt.Fprintf(&b, "repo1-type=s3\nrepo1-path=/pgbackrest/repo1\nrepo1-s3-endpoint=%s\nrepo1-storage-host=%s\nrepo1-storage-port=9000\n", t.Host, t.Host)
		fmt.Fprintf(&b, "repo1-s3-bucket=%s\nrepo1-s3-key=%s\nrepo1-s3-key-secret=%s\nrepo1-s3-region=us-east-1\nrepo1-s3-uri-style=path\n", t.Bucket, t.Access, t.Secret)
		b.WriteString("repo1-storage-ca-file=/etc/pgbackrest/minio-ca.crt\n")
	} else {
		fmt.Fprintf(&b, "repo1-path=%s\n", pgbackrestPath(c))
	}
	b.WriteString("repo1-retention-full=2\nstart-fast=y\nlog-level-console=info\n\n[db]\npg1-path=DBLAUNCH_DATA\npg1-port=5432\npg1-socket-path=/var/run/postgresql\n")
	return b.String()
}

func pgbackrestPath(c *plan.Component) string {
	if r := c.Get("repo"); r != "" {
		return r
	}
	return "/var/lib/pgbackrest"
}

func pgbackrestSteps(g *engine.Graph, x *Ctx, n *plan.Node, c *plan.Component) {
	pg := componentOf(n, isPostgres)
	configure := StepID(n.Name, c.Keyword, "configure")
	if pg == nil {
		g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
			Run: func(context.Context) error { return fmt.Errorf("pgbackrest needs pg or ppg on %s", n.Name) }})
		return
	}
	var target *minioTarget
	deps := []string{StepID(n.Name, pg.Keyword, "configure")}
	if s3 := c.Get("s3"); s3 != "" {
		t, err := parseS3(x, s3)
		if err != nil {
			g.Add(engine.Step{ID: configure, Node: n.Name, Deps: []string{BootStep(n.Name)},
				Run: func(context.Context) error { return err }})
			return
		}
		target = &t
		deps = append(deps, StepID(t.Node, "minio", "configure"))
	}
	if m := nfsMountStep(n); m != "" {
		deps = append(deps, m) // repo= may be on the share
	}
	patroni := hasKeyword(n, "patroni")
	primary := pg.Get("master") == ""
	if patroni {
		// The stanza is created on the leader once Patroni runs it.
		root, _ := patroniCluster(x.Plan, n.Name)
		primary = root == n.Name && patroniComponent(n).Get("standby") == ""
		if primary {
			deps = append(deps, StepID(n.Name, "patroni", "start"))
		}
	}
	g.Add(engine.Step{
		ID: configure, Node: n.Name, Deps: deps, Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			var b strings.Builder
			b.WriteString(pgEnv(pgMajor(pg)))
			if target != nil {
				ca, err := minioCA(ctx, x, target.Node)
				if err != nil && target.TLS {
					return fmt.Errorf("reading the MinIO CA from %s: %w", target.Node, err)
				}
				if target.Bucket != "" {
					if _, err := x.Exec(ctx, target.Node, "mc --insecure mb --ignore-existing local/"+target.Bucket+" >/dev/null"); err != nil {
						return err
					}
				}
				fmt.Fprintf(&b, "mkdir -p /etc/pgbackrest\nprintf '%%s' %s > /etc/pgbackrest/minio-ca.crt\n", shellQuote(ca))
			} else {
				fmt.Fprintf(&b, "mkdir -p %[1]s; chown postgres: %[1]s; chmod 750 %[1]s\n", shellQuote(pgbackrestPath(c)))
			}
			fmt.Fprintf(&b, `mkdir -p /etc/pgbackrest /var/log/pgbackrest /var/spool/pgbackrest
chown postgres: /var/log/pgbackrest /var/spool/pgbackrest
cat > /etc/pgbackrest/pgbackrest.conf <<'DBLAUNCH_PGBR'
%s
DBLAUNCH_PGBR
sed -i "s#DBLAUNCH_DATA#$DATA#" /etc/pgbackrest/pgbackrest.conf
chown -R root:postgres /etc/pgbackrest; chmod 750 /etc/pgbackrest; chmod 640 /etc/pgbackrest/*
ln -sf /etc/pgbackrest/pgbackrest.conf /etc/pgbackrest.conf
`, pgbackrestConfig(x, c, target))
			const stanza = `pg pgbackrest --stanza=db stanza-create >/tmp/dblaunch-stanza.log 2>&1 || { cat /tmp/dblaunch-stanza.log; exit 1; }
pg pgbackrest --stanza=db check >/tmp/dblaunch-check.log 2>&1 || { cat /tmp/dblaunch-check.log; exit 1; }
`
			target := n.Name
			if primary && patroni {
				// After a failover (a playbook rerun) this node is a
				// standby: the stanza commands run on the current leader.
				leader, err := patroniLeader(ctx, x, n.Name)
				if err != nil {
					return err
				}
				if ln := x.Node(leader); ln == nil || !hasKeyword(ln, "pgbackrest") {
					return fmt.Errorf("the Patroni leader %s has no pgbackrest", leader)
				}
				target = leader
			}
			if primary && target == n.Name {
				b.WriteString(stanza)
			}
			if _, err := x.Exec(ctx, n.Name, b.String()); err != nil {
				return err
			}
			if primary && target != n.Name {
				_, err := x.Exec(ctx, target, pgEnv(pgMajor(pg))+stanza)
				return err
			}
			return nil
		},
	})
}

// pgbackrestBackup takes a full backup and proves the repository lists
// it with status ok.
func pgbackrestBackup(ctx context.Context, x *Ctx, node string) error {
	if _, err := x.Exec(ctx, node, `cd /tmp && runuser -u postgres -- pgbackrest --stanza=db --type=full --process-max=4 backup >/tmp/dblaunch-backup.log 2>&1 || { tail -20 /tmp/dblaunch-backup.log; exit 1; }`); err != nil {
		return err
	}
	out, err := x.Exec(ctx, node, "cd /tmp && runuser -u postgres -- pgbackrest --stanza=db info --output=json")
	if err != nil {
		return err
	}
	var info []struct {
		Backup []struct {
			Type string `json:"type"`
		} `json:"backup"`
		Status struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil || len(info) == 0 {
		return fmt.Errorf("pgbackrest info: %q", out)
	}
	if info[0].Status.Code != 0 || len(info[0].Backup) == 0 {
		return fmt.Errorf("pgbackrest info: %s, %d backups", info[0].Status.Message, len(info[0].Backup))
	}
	return nil
}

func pgbackrestChecks(x *Ctx, n *plan.Node, c *plan.Component) []Check {
	pg := componentOf(n, isPostgres)
	if pg == nil {
		return nil
	}
	primary := pg.Get("master") == ""
	patroni := hasKeyword(n, "patroni")
	if patroni {
		root, _ := patroniCluster(x.Plan, n.Name)
		primary = root == n.Name && patroniComponent(n).Get("standby") == ""
	}
	if !primary {
		return nil
	}
	where := "repository " + pgbackrestPath(c)
	if s3 := c.Get("s3"); s3 != "" {
		where = "MinIO on " + s3
	}
	if !patroni {
		return []Check{{Name: "a full backup reaches " + where, Run: func(ctx context.Context) error {
			return pgbackrestBackup(ctx, x, n.Name)
		}}}
	}
	// One check per Patroni cluster, run on whichever member leads it
	// now: after a failover the first node is a replica.
	return []Check{{Name: "a full backup from the Patroni leader reaches " + where, Run: func(ctx context.Context) error {
		leader, err := patroniLeader(ctx, x, n.Name)
		if err != nil {
			return err
		}
		ln := x.Node(leader)
		if ln == nil || !hasKeyword(ln, "pgbackrest") {
			return fmt.Errorf("the Patroni leader %s has no pgbackrest", leader)
		}
		if leader != n.Name {
			// A repository on the leader's own disk may not hold the
			// stanza yet; stanza-create leaves an existing one as it is.
			if _, err := x.Exec(ctx, leader, `cd /tmp && runuser -u postgres -- pgbackrest --stanza=db stanza-create >/tmp/dblaunch-stanza.log 2>&1 || { tail -20 /tmp/dblaunch-stanza.log; exit 1; }`); err != nil {
				return err
			}
		}
		return pgbackrestBackup(ctx, x, leader)
	}}}
}

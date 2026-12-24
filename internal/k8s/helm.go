package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/plan"
)

// helmCharts are Percona's operator and database charts per keyword. As
// in anydbver, `helm` installs both from the Percona chart repository at
// the operator version, and the database release is named after
// cluster-name, so the cluster becomes <name>-<db chart> (db1-pg-db).
var helmCharts = map[string][2]string{
	"percona-postgresql-operator":     {"pg-operator", "pg-db"},
	"percona-server-mongodb-operator": {"psmdb-operator", "psmdb-db"},
	"percona-xtradb-cluster-operator": {"pxc-operator", "pxc-db"},
	"percona-server-mysql-operator":   {"ps-operator", "ps-db"},
}

// helmFullname is the name the Percona database charts give their CR:
// the release, or release-chart when the release does not contain the
// chart name, cut to 21 characters.
func helmFullname(release, chart string) string {
	n := release
	if !strings.Contains(release, chart) {
		n = release + "-" + chart
	}
	if len(n) > 21 {
		n = n[:21]
	}
	return strings.TrimSuffix(n, "-")
}

func helmRelease(c *plan.Component) string {
	if n := c.Get("cluster-name"); n != "" {
		return n
	}
	return "cluster1"
}

// installHelm installs an operator and its database with Helm, then
// applies dbLaunch's CR edits (replicas, db-version, standby, backups,
// PMM) to the CR the chart made, so both install paths give the same
// cluster.
func installHelm(ctx context.Context, kc string, c *plan.Component, op Operator, ns, ver string, t *S3Target, pmm bool) error {
	ch, ok := helmCharts[c.Keyword]
	if !ok {
		return fmt.Errorf("%s,helm: no Helm chart for this operator", c.Keyword)
	}
	env := helmEnv(kc)
	if _, err := run(ctx, env, "helm", "upgrade", "--install", ch[0], ch[0], "--repo", perconaCharts, "--version", ver,
		"-n", ns, "--create-namespace", "--wait", "--timeout", "10m"); err != nil {
		return err
	}
	name := ClusterNameOf(c)
	if _, err := run(ctx, env, "helm", "upgrade", "--install", helmRelease(c), ch[1], "--repo", perconaCharts, "--version", ver,
		"-n", ns, "--set", "fullnameOverride="+name, "--timeout", "10m"); err != nil {
		return err
	}
	// The operator may update the CR meanwhile: on a conflict, read it
	// again and redo the edits.
	return waitUntil(ctx, 2*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		js, err := Kubectl(ctx, kc, "-n", ns, "get", op.Resource, name, "-o", "json")
		if err != nil {
			return false, "", err
		}
		var cr map[string]any
		if err := json.Unmarshal([]byte(js), &cr); err != nil {
			return false, "", fmt.Errorf("%s/%s: %w", op.Resource, name, err)
		}
		for _, k := range []string{"managedFields", "uid", "creationTimestamp", "generation"} {
			delete(path(cr, "metadata"), k)
		}
		delete(cr, "status")
		if err := editCR(ctx, op, ver, c, cr); err != nil {
			return false, "", err
		}
		extra, err := applyBackups(c, cr, t)
		if err != nil {
			return false, "", err
		}
		if t != nil && (c.Keyword == "percona-postgresql-operator") {
			// The chart's repo1 volume goes with the move to S3.
			if repos, ok := path(cr, "spec", "backups", "pgbackrest")["repos"].([]any); ok && len(repos) > 0 {
				if r, ok := repos[0].(map[string]any); ok {
					delete(r, "volume")
				}
			}
		}
		if err := applyObjects(ctx, kc, ns, extra); err != nil {
			return false, "", err
		}
		if pmm && PMMMonitored(c) {
			sec, err := wirePMM(ctx, kc, c, ver, cr)
			if err != nil {
				return false, "", stop(err)
			}
			if err := applyPMMSecret(ctx, kc, ns, sec); err != nil {
				return false, "", err
			}
		}
		b, _ := json.Marshal(cr)
		// replace, not apply: fields the chart set and dbLaunch dropped
		// must go.
		_, err = KubectlIn(ctx, kc, string(b), "replace", "-n", ns, "-f", "-")
		return err == nil, "", err
	})
}

// HelmCharts returns the operator and database charts of a keyword.
func HelmCharts(keyword string) ([2]string, bool) {
	ch, ok := helmCharts[keyword]
	return ch, ok
}

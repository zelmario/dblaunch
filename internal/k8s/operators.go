package k8s

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/keywords"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Default versions, the same as anydbver's, so a keyword without a
// version deploys what users got before.
const (
	DefaultCertManager = "1.21.2"
	DefaultPG          = "3.1.0"
	DefaultPSMDB       = "1.23.1"
	DefaultPXC         = "1.20.0"
	DefaultPS          = "1.2.0"
	DefaultCNPG        = "1.30.1"
	DefaultCrunchy     = "6.0.2"
)

// Operator describes one database operator keyword.
type Operator struct {
	Keyword   string
	Repo      string // GitHub owner/repo
	Default   string // default operator version
	Namespace string // default namespace
	Resource  string // CR resource for kubectl, e.g. perconapgcluster
}

// Operators by keyword.
var Operators = map[string]Operator{
	"percona-postgresql-operator":     {"percona-postgresql-operator", "percona/percona-postgresql-operator", DefaultPG, "pgo", "perconapgcluster"},
	"percona-server-mongodb-operator": {"percona-server-mongodb-operator", "percona/percona-server-mongodb-operator", DefaultPSMDB, "psmdb", "perconaservermongodb"},
	"percona-xtradb-cluster-operator": {"percona-xtradb-cluster-operator", "percona/percona-xtradb-cluster-operator", DefaultPXC, "pxc", "perconaxtradbcluster"},
	"percona-server-mysql-operator":   {"percona-server-mysql-operator", "percona/percona-server-mysql-operator", DefaultPS, "default", "perconaservermysql"},
	"cloudnative-pg-operator":         {"cloudnative-pg-operator", "cloudnative-pg/cloudnative-pg", DefaultCNPG, "cnpg", "clusters.postgresql.cnpg.io"},
	"crunchy-postgres-operator":       {"crunchy-postgres-operator", "CrunchyData/postgres-operator", DefaultCrunchy, "crunchy", "postgresclusters.postgres-operator.crunchydata.com"},
}

// version returns the operator version of a component.
func version(c *plan.Component, def string) string {
	v := strings.TrimPrefix(c.Spec, "v")
	if v == "" || v == "latest" {
		return def
	}
	return v
}

// Namespace of an operator component.
func Namespace(c *plan.Component) string {
	if ns := c.Get("namespace"); ns != "" {
		return ns
	}
	return Operators[c.Keyword].Namespace
}

// ClusterNameOf is the CR name.
func ClusterNameOf(c *plan.Component) string {
	if ch, ok := helmCharts[c.Keyword]; ok && c.Has("helm") {
		return helmFullname(helmRelease(c), ch[1])
	}
	if n := c.Get("cluster-name"); n != "" {
		return n
	}
	return "cluster1"
}

// fetch downloads a URL once into the cache and returns its content.
func fetch(ctx context.Context, url string) (string, error) {
	key := strings.NewReplacer("https://", "", "/", "_", ":", "_").Replace(url)
	p := filepath.Join(DataDir(), "k8s", "cache", key)
	if b, err := os.ReadFile(p); err == nil {
		return string(b), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
		_ = os.WriteFile(p, b, 0o644)
	}
	return string(b), nil
}

func raw(repo, version, path string) string {
	return "https://raw.githubusercontent.com/" + repo + "/v" + version + "/" + path
}

// releaseImages reads e2e-tests/release_versions of a Percona operator:
// the images each operator release is tested with.
func releaseImages(ctx context.Context, op Operator, ver string) map[string]string {
	out := map[string]string{}
	s, err := fetch(ctx, raw(op.Repo, ver, "e2e-tests/release_versions"))
	if err != nil {
		return out
	}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if ok && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}

// InstallCertManager applies cert-manager's release manifest and waits
// until its webhook admits objects.
func InstallCertManager(ctx context.Context, kc string, c *plan.Component) error {
	ver := version(c, DefaultCertManager)
	manifest, err := fetch(ctx, "https://github.com/cert-manager/cert-manager/releases/download/v"+ver+"/cert-manager.yaml")
	if err != nil {
		return err
	}
	if _, err := KubectlIn(ctx, kc, manifest, "apply", "--server-side", "--force-conflicts", "-f", "-"); err != nil {
		return err
	}
	if _, err := Kubectl(ctx, kc, "-n", "cert-manager", "wait", "--for=condition=Available", "deployment", "--all", "--timeout=600s"); err != nil {
		return err
	}
	// The webhook answers once a server-side dry run of an Issuer passes.
	issuer := `{"apiVersion":"cert-manager.io/v1","kind":"Issuer","metadata":{"name":"dblaunch-probe","namespace":"default"},"spec":{"selfSigned":{}}}`
	return waitUntil(ctx, 3*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := KubectlIn(ctx, kc, issuer, "apply", "--dry-run=server", "-f", "-")
		return err == nil, "", err
	})
}

// InstallOperator installs an operator in its namespace and applies its
// database cluster.
// t, when not nil, is where the cluster sends its backups. pmm says the
// node runs k8s-pmm, which must be ready: the cluster is monitored by it.
func InstallOperator(ctx context.Context, kc string, c *plan.Component, t *S3Target, pmm bool) error {
	op, ok := Operators[c.Keyword]
	if !ok {
		return fmt.Errorf("%s is not supported by this build yet", c.Keyword)
	}
	ns := Namespace(c)
	ver := version(c, op.Default)
	if out, err := Kubectl(ctx, kc, "create", "namespace", ns); err != nil && !strings.Contains(out, "AlreadyExists") {
		return err
	}
	if err := ensureBucket(ctx, kc, t); err != nil {
		return err
	}
	switch c.Keyword {
	case "cloudnative-pg-operator":
		if t != nil {
			return fmt.Errorf("k8s-cnpg: backups to S3 are not wired, as in anydbver; drop s3= and bucket=")
		}
		return installCNPG(ctx, kc, c, ns, ver)
	case "crunchy-postgres-operator":
		return installCrunchy(ctx, kc, c, ns, ver, t)
	}
	if c.Has("helm") {
		return installHelm(ctx, kc, c, op, ns, ver, t, pmm)
	}
	bundle, err := fetch(ctx, raw(op.Repo, ver, "deploy/bundle.yaml"))
	if err != nil {
		return err
	}
	if _, err := KubectlIn(ctx, kc, bundle, "apply", "--server-side", "--force-conflicts", "-n", ns, "-f", "-"); err != nil {
		return err
	}
	crYAML, err := fetch(ctx, raw(op.Repo, ver, "deploy/cr.yaml"))
	if err != nil {
		return err
	}
	// kubectl turns the vendor's YAML into JSON, which is edited here. It
	// needs the new CRDs in its discovery, which takes a moment. kubectl
	// wait fails at once on a CRD the API server has not given conditions
	// yet ("<nil> is of the type <nil>"), so the wait is retried.
	if err := waitUntil(ctx, 3*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := Kubectl(ctx, kc, "wait", "--for=condition=Established", "crd", "--all", "--timeout=30s")
		return err == nil, "", err
	}); err != nil {
		return err
	}
	var js string
	if err := waitUntil(ctx, time.Minute, time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := KubectlIn(ctx, kc, crYAML, "create", "--dry-run=client", "-o", "json", "-f", "-")
		js = out
		return err == nil, "", err
	}); err != nil {
		return err
	}
	var cr map[string]any
	if err := json.Unmarshal([]byte(js), &cr); err != nil {
		return fmt.Errorf("%s cr.yaml: %w", c.Keyword, err)
	}
	if err := editCR(ctx, op, ver, c, cr); err != nil {
		return err
	}
	extra, err := applyBackups(c, cr, t)
	if err != nil {
		return err
	}
	if err := applyObjects(ctx, kc, ns, extra); err != nil {
		return err
	}
	if pmm && PMMMonitored(c) {
		sec, err := wirePMM(ctx, kc, c, ver, cr)
		if err != nil {
			return err
		}
		if err := applyPMMSecret(ctx, kc, ns, sec); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(cr)
	// The operator's webhook and CRDs may need a moment after the bundle.
	return waitUntil(ctx, 2*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := KubectlIn(ctx, kc, string(b), "apply", "-n", ns, "-f", "-")
		return err == nil, "", err
	})
}

// path returns the map at keys, creating it.
func path(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		next, ok := m[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	return m
}

func editCR(ctx context.Context, op Operator, ver string, c *plan.Component, cr map[string]any) error {
	path(cr, "metadata")["name"] = ClusterNameOf(c)
	delete(path(cr, "metadata"), "namespace")
	spec := path(cr, "spec")
	replicas := -1
	if r := c.Get("replicas"); r != "" {
		n, err := strconv.Atoi(r)
		if err != nil || n < 1 {
			return fmt.Errorf("replicas=%s: want a positive number", r)
		}
		replicas = n
	}
	imgs := releaseImages(ctx, op, ver)
	dbv := c.Get("db-version")
	switch c.Keyword {
	case "percona-postgresql-operator":
		if replicas < 0 {
			replicas = 3
		}
		if inst, ok := spec["instances"].([]any); ok && len(inst) > 0 {
			if m, ok := inst[0].(map[string]any); ok {
				m["replicas"] = replicas
			}
		}
		if dbv != "" {
			maj, _, _ := strings.Cut(dbv, ".")
			n, err := strconv.Atoi(maj)
			if err != nil {
				return fmt.Errorf("db-version=%s: want a PostgreSQL major or version", dbv)
			}
			spec["postgresVersion"] = n
			if strings.Contains(dbv, ".") {
				spec["image"] = "docker.io/percona/percona-distribution-postgresql:" + dbv
			} else if img := imgs["IMAGE_POSTGRESQL"+maj]; img != "" {
				spec["image"] = "docker.io/" + img
			} else {
				return fmt.Errorf("db-version=%s: operator %s has no PostgreSQL %s image", dbv, ver, maj)
			}
			if img := imgs["IMAGE_PGBOUNCER"+maj]; img != "" {
				path(spec, "proxy", "pgBouncer")["image"] = "docker.io/" + img
			}
			if img := imgs["IMAGE_BACKREST"+maj]; img != "" {
				path(spec, "backups", "pgbackrest")["image"] = "docker.io/" + img
			}
		}
		if c.Has("standby") {
			path(spec, "standby")["enabled"] = true
			path(spec, "standby")["repoName"] = "repo1"
		}
	case "percona-server-mongodb-operator":
		if rs, ok := spec["replsets"].([]any); ok && len(rs) > 0 && replicas > 0 {
			if m, ok := rs[0].(map[string]any); ok {
				m["size"] = replicas
			}
		}
		if replicas > 0 && replicas < 3 {
			path(spec, "unsafeFlags")["replsetSize"] = true
			spec["allowUnsafeConfigurations"] = true
		}
		if sh := c.Get("shards"); sh == "0" {
			path(spec, "sharding")["enabled"] = false
		} else if sh != "" {
			// One replica set per shard, copied from the CR's first one.
			k, err := strconv.Atoi(sh)
			if err != nil || k < 1 || k > 16 {
				return fmt.Errorf("shards=%s: give a number of shards from 0 to 16", sh)
			}
			rs, _ := spec["replsets"].([]any)
			if len(rs) == 0 {
				return fmt.Errorf("shards=%s: the operator's CR has no replica set to copy", sh)
			}
			first, _ := rs[0].(map[string]any)
			var out []any
			for i := 0; i < k; i++ {
				m := deepCopyMap(first)
				m["name"] = fmt.Sprintf("rs%d", i)
				out = append(out, m)
			}
			spec["replsets"] = out
			path(spec, "sharding")["enabled"] = true
		}
		if dbv != "" {
			key := "IMAGE_MONGOD" + strings.ReplaceAll(majorMinor(dbv), ".", "")
			if strings.Count(dbv, ".") >= 2 {
				spec["image"] = "percona/percona-server-mongodb:" + dbv
			} else if img := imgs[key]; img != "" {
				spec["image"] = img
			} else {
				return fmt.Errorf("db-version=%s: operator %s has no image for it", dbv, ver)
			}
		}
	case "percona-xtradb-cluster-operator":
		if replicas > 0 {
			path(spec, "pxc")["size"] = replicas
			path(spec, "haproxy")["size"] = replicas
			path(spec, "proxysql")["size"] = replicas
			if replicas < 3 {
				path(spec, "unsafeFlags")["pxcSize"] = true
				path(spec, "unsafeFlags")["proxySize"] = true
				spec["allowUnsafeConfigurations"] = true
			}
		}
		if c.Has("proxysql") {
			path(spec, "haproxy")["enabled"] = false
			path(spec, "proxysql")["enabled"] = true
		}
		if dbv != "" {
			mm := strings.ReplaceAll(majorMinor(dbv), ".", "")
			if strings.Count(dbv, ".") >= 2 {
				path(spec, "pxc")["image"] = "percona/percona-xtradb-cluster:" + dbv
			} else if img := imgs["IMAGE_PXC"+mm]; img != "" {
				path(spec, "pxc")["image"] = img
			} else {
				return fmt.Errorf("db-version=%s: operator %s has no image for it", dbv, ver)
			}
			if img := imgs["IMAGE_BACKUP"+mm]; img != "" {
				path(spec, "backup")["image"] = img
			}
		}
	case "percona-server-mysql-operator":
		if replicas > 0 {
			path(spec, "mysql")["size"] = replicas
			if replicas < 3 {
				path(spec, "unsafeFlags")["mysqlSize"] = true
			}
		}
	}
	return nil
}

func majorMinor(v string) string {
	p := strings.Split(v, ".")
	if len(p) >= 2 {
		return p[0] + "." + p[1]
	}
	return v
}

func installCNPG(ctx context.Context, kc string, c *plan.Component, ns, ver string) error {
	manifest, err := fetch(ctx, "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v"+ver+"/cnpg-"+ver+".yaml")
	if err != nil {
		return err
	}
	if _, err := KubectlIn(ctx, kc, manifest, "apply", "--server-side", "--force-conflicts", "-f", "-"); err != nil {
		return err
	}
	if _, err := Kubectl(ctx, kc, "-n", "cnpg-system", "wait", "--for=condition=Available", "deployment/cnpg-controller-manager", "--timeout=600s"); err != nil {
		return err
	}
	replicas := 3
	if r := c.Get("replicas"); r != "" {
		n, err := strconv.Atoi(r)
		if err != nil || n < 1 {
			return fmt.Errorf("replicas=%s: want a positive number", r)
		}
		replicas = n
	}
	storage := c.Get("storage")
	if storage == "" {
		storage = "1Gi"
	}
	spec := map[string]any{
		"instances":             replicas,
		"enableSuperuserAccess": true,
		"storage":               map[string]any{"size": storage},
	}
	if v := c.Get("db-version"); v != "" {
		spec["imageName"] = "ghcr.io/cloudnative-pg/postgresql:" + v
	}
	if m := c.Get("memory"); m != "" {
		spec["resources"] = map[string]any{"requests": map[string]any{"memory": m}, "limits": map[string]any{"memory": m}}
	}
	cr := map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": ClusterNameOf(c)}, "spec": spec}
	b, _ := json.Marshal(cr)
	return waitUntil(ctx, 2*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := KubectlIn(ctx, kc, string(b), "apply", "-n", ns, "-f", "-")
		return err == nil, "", err
	})
}

// WaitReady waits until the operator reports the database cluster ready.
func WaitReady(ctx context.Context, kc string, c *plan.Component, timeout time.Duration) error {
	op := Operators[c.Keyword]
	ns, name := Namespace(c), ClusterNameOf(c)
	return waitUntil(ctx, timeout, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		jp := "{.status.state}"
		switch c.Keyword {
		case "cloudnative-pg-operator":
			jp = "{.status.phase}"
		case "crunchy-postgres-operator":
			// No state field: every instance set has all replicas ready.
			jp = "{range .status.instances[*]}{.replicas}/{.readyReplicas} {end}"
		}
		out, err := Kubectl(ctx, kc, "-n", ns, "get", op.Resource, name, "-o", "jsonpath="+jp)
		if err != nil {
			return false, "", err
		}
		st := strings.TrimSpace(out)
		if c.Keyword == "crunchy-postgres-operator" && st != "" {
			all := true
			for _, f := range strings.Fields(st) {
				a, b, _ := strings.Cut(f, "/")
				all = all && a != "" && a == b
			}
			if all {
				return true, "", nil
			}
		}
		if st == "ready" || st == "Cluster in healthy state" {
			return true, "", nil
		}
		if a := Activity(ctx, kc, ns); a != "" {
			engine.Report(ctx, a)
		}
		return false, fmt.Sprintf("%s/%s in %s: %q", op.Resource, name, ns, st), nil
	})
}

func secret(ctx context.Context, kc, ns, name, key string) (string, error) {
	out, err := Kubectl(ctx, kc, "-n", ns, "get", "secret", name, "-o", "jsonpath={.data."+key+"}")
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	return string(b), err
}

func podBy(ctx context.Context, kc, ns, selector string) (string, error) {
	out, err := Kubectl(ctx, kc, "-n", ns, "get", "pod", "-l", selector, "-o", "jsonpath={.items[0].metadata.name}")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("no pod matches %s in %s", selector, ns)
	}
	return strings.TrimSpace(out), nil
}

// pgPod returns the pod and container of a PostgreSQL operator cluster's
// primary. A standby has no primary: any instance answers read-only.
func pgPod(ctx context.Context, kc string, c *plan.Component) (string, string, error) {
	ns, name := Namespace(c), ClusterNameOf(c)
	if c.Keyword == "cloudnative-pg-operator" {
		p, err := podBy(ctx, kc, ns, "cnpg.io/cluster="+name+",cnpg.io/instanceRole=primary")
		return p, "postgres", err
	}
	sel := "postgres-operator.crunchydata.com/cluster=" + name + ",postgres-operator.crunchydata.com/role in (master,primary)"
	if c.Has("standby") {
		sel = "postgres-operator.crunchydata.com/cluster=" + name + ",postgres-operator.crunchydata.com/data=postgres"
	}
	p, err := podBy(ctx, kc, ns, sel)
	return p, "database", err
}

// Query proves the database answers: it runs a query in the primary pod.
func Query(ctx context.Context, kc string, c *plan.Component) error {
	ns, name := Namespace(c), ClusterNameOf(c)
	var pod, container string
	var cmd []string
	switch c.Keyword {
	case "percona-postgresql-operator", "crunchy-postgres-operator", "cloudnative-pg-operator":
		p, ctr, err := pgPod(ctx, kc, c)
		if err != nil {
			return err
		}
		pod, container, cmd = p, ctr, []string{"psql", "-tAc", "SELECT 1"}
	case "percona-server-mongodb-operator":
		sec := secretsName(ctx, kc, c, "{.spec.secrets.users}")
		user, err := secret(ctx, kc, ns, sec, "MONGODB_DATABASE_ADMIN_USER")
		if err != nil {
			return err
		}
		pass, err := secret(ctx, kc, ns, sec, "MONGODB_DATABASE_ADMIN_PASSWORD")
		if err != nil {
			return err
		}
		pod, container = name+"-rs0-0", "mongod"
		eval := `db.runCommand({ping: 1}).ok`
		if k, _ := strconv.Atoi(c.Get("shards")); k > 0 {
			// Through mongos, which must list every shard.
			pod, container = name+"-mongos-0", "mongos"
			eval = fmt.Sprintf(`db.adminCommand({listShards: 1}).shards.length == %d ? 1 : "shards: " + db.adminCommand({listShards: 1}).shards.length`, k)
		}
		cmd = []string{"env", "U=" + user, "P=" + pass, "E=" + eval, "bash", "-c", `c=mongosh; command -v mongosh >/dev/null || c=mongo; $c --quiet -u "$U" -p "$P" --authenticationDatabase admin --eval "$E"`}
	case "percona-xtradb-cluster-operator":
		pass, err := secret(ctx, kc, ns, secretsName(ctx, kc, c, "{.spec.secretsName}"), "root")
		if err != nil {
			return err
		}
		pod, container = name+"-pxc-0", "pxc"
		cmd = []string{"env", "MYSQL_PWD=" + pass, "mysql", "-uroot", "-Nse", "SELECT 1"}
	case "percona-server-mysql-operator":
		pass, err := secret(ctx, kc, ns, secretsName(ctx, kc, c, "{.spec.secretsName}"), "root")
		if err != nil {
			return err
		}
		pod, container = name+"-mysql-0", "mysql"
		cmd = []string{"env", "MYSQL_PWD=" + pass, "mysql", "-uroot", "-Nse", "SELECT 1"}
	default:
		return nil
	}
	out, err := Kubectl(ctx, kc, append([]string{"-n", ns, "exec", pod, "-c", container, "--"}, cmd...)...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(lastLine(out)) != "1" {
		return fmt.Errorf("query in %s/%s returned %q", ns, pod, strings.TrimSpace(out))
	}
	dbv := c.Get("db-version")
	if dbv == "" {
		return nil
	}
	// db-version= must be the server that runs, not only an image that
	// was asked for: the same query, for the version.
	ver := map[string]string{"psql": "SHOW server_version", "mysql": "SELECT VERSION()"}
	vcmd := append([]string(nil), cmd...)
	switch {
	case c.Keyword == "percona-server-mongodb-operator":
		vcmd[len(vcmd)-1] = strings.Replace(vcmd[len(vcmd)-1], `--eval "$E"`, `--eval "db.version()"`, 1)
	case len(vcmd) > 0 && vcmd[len(vcmd)-1] == "SELECT 1":
		tool := "psql"
		if strings.Contains(strings.Join(vcmd, " "), "mysql") {
			tool = "mysql"
		}
		vcmd[len(vcmd)-1] = ver[tool]
	}
	out, err = Kubectl(ctx, kc, append([]string{"-n", ns, "exec", pod, "-c", container, "--"}, vcmd...)...)
	if err != nil {
		return err
	}
	got := strings.TrimSpace(lastLine(out))
	want, _, _ := strings.Cut(dbv, "-")
	if !strings.HasPrefix(got, want) {
		return fmt.Errorf("%s/%s runs %s, not db-version=%s", ns, pod, got, dbv)
	}
	return nil
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

// InstallMinIO runs MinIO in the default namespace as service
// minio-service, with anydbver's keys and bucket. Unless certs=none it
// serves TLS with a self-signed certificate on port 443 (and 9000), as
// anydbver does, which pgBackRest needs.
func InstallMinIO(ctx context.Context, kc string, c *plan.Component) error {
	tls := MinIOTLS(c)
	args, probe, ports := `["server", "/data", "--address", ":9000", "--console-address", ":9090"]`, "HTTP",
		"[{name: s3, port: 9000, targetPort: 9000}, {name: console, port: 9090, targetPort: 9090}]"
	mounts, vols := "[{name: data, mountPath: /data}]", "[{name: data, emptyDir: {}}]"
	if tls {
		crt, key, err := minioCert()
		if err != nil {
			return err
		}
		sec := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "minio-service-tls", "namespace": "default"},
			"stringData": map[string]any{"public.crt": crt, "private.key": key}}
		b, _ := json.Marshal(sec)
		// Keep the certificate of an earlier run: pods may trust it.
		if _, err := Kubectl(ctx, kc, "-n", "default", "get", "secret", "minio-service-tls"); err != nil {
			if _, err := KubectlIn(ctx, kc, string(b), "apply", "-f", "-"); err != nil {
				return err
			}
		}
		args = `["server", "/data", "--address", ":9000", "--console-address", ":9090", "--certs-dir", "/certs"]`
		probe = "HTTPS"
		ports = "[{name: https, port: 443, targetPort: 9000}, {name: s3, port: 9000, targetPort: 9000}, {name: console, port: 9090, targetPort: 9090}]"
		mounts = "[{name: data, mountPath: /data}, {name: certs, mountPath: /certs, readOnly: true}]"
		vols = "[{name: data, emptyDir: {}}, {name: certs, secret: {secretName: minio-service-tls}}]"
	}
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata: {name: minio-secret, namespace: default}
stringData: {rootUser: %[1]s, rootPassword: %[2]s}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: minio, namespace: default, labels: {app: minio}, annotations: {dblaunch/tls: "%[3]t"}}
spec:
  replicas: 1
  selector: {matchLabels: {app: minio}}
  template:
    metadata: {labels: {app: minio}}
    spec:
      containers:
      - name: minio
        image: docker.io/pgsty/minio:latest
        args: %[4]s
        env:
        - {name: MINIO_ROOT_USER, valueFrom: {secretKeyRef: {name: minio-secret, key: rootUser}}}
        - {name: MINIO_ROOT_PASSWORD, valueFrom: {secretKeyRef: {name: minio-secret, key: rootPassword}}}
        ports: [{containerPort: 9000}, {containerPort: 9090}]
        readinessProbe: {httpGet: {path: /minio/health/ready, port: 9000, scheme: %[5]s}, periodSeconds: 2}
        volumeMounts: %[7]s
      volumes: %[8]s
---
apiVersion: v1
kind: Service
metadata: {name: minio-service, namespace: default}
spec:
  selector: {app: minio}
  ports: %[6]s
`, MinIOAccess, MinIOSecret, tls, args, probe, ports, mounts, vols)
	if _, err := KubectlIn(ctx, kc, manifest, "apply", "-f", "-"); err != nil {
		return err
	}
	if _, err := Kubectl(ctx, kc, "-n", "default", "rollout", "status", "deployment/minio", "--timeout=300s"); err != nil {
		return err
	}
	_, err := mc(ctx, kc, tls, "mb --ignore-existing local/"+MinIOBucket+" >/dev/null")
	return err
}

// MinIOReady checks the bucket exists.
func MinIOReady(ctx context.Context, kc string) error {
	_, err := mc(ctx, kc, minioTLSInPod(ctx, kc), "ls local/"+MinIOBucket+" >/dev/null")
	return err
}

// installCrunchy installs Crunchy's PGO from its published Helm chart (an
// OCI artifact, so no git checkout) and applies a PostgresCluster.
func installCrunchy(ctx context.Context, kc string, c *plan.Component, ns, ver string, t *S3Target) error {
	if _, err := run(ctx, helmEnv(kc), "helm", "upgrade", "--install", "pgo", "oci://registry.developers.crunchydata.com/crunchydata/pgo",
		"--version", ver, "-n", ns, "--create-namespace",
		// Watch only its namespace: Percona's PG operator, a fork, uses the
		// same PostgresCluster resource and must not be reconciled twice.
		"--set", "singleNamespace=true", "--wait", "--timeout", "5m"); err != nil {
		return err
	}
	replicas := 3
	if r := c.Get("replicas"); r != "" {
		n, err := strconv.Atoi(r)
		if err != nil || n < 1 {
			return fmt.Errorf("replicas=%s: want a positive number", r)
		}
		replicas = n
	}
	storage := c.Get("storage")
	if storage == "" {
		storage = "1Gi"
	}
	pgv := 17
	if v := c.Get("db-version"); v != "" {
		maj, _, _ := strings.Cut(v, ".")
		n, err := strconv.Atoi(maj)
		if err != nil {
			return fmt.Errorf("db-version=%s: want a PostgreSQL major", v)
		}
		pgv = n
	}
	vol := map[string]any{"accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": storage}}}
	inst := map[string]any{"name": "instance1", "replicas": replicas, "dataVolumeClaimSpec": vol}
	if m := c.Get("memory"); m != "" {
		inst["resources"] = map[string]any{"requests": map[string]any{"memory": m}, "limits": map[string]any{"memory": m}}
	}
	spec := map[string]any{
		"postgresVersion": pgv,
		"instances":       []any{inst},
		"backups": map[string]any{"pgbackrest": map[string]any{"repos": []any{
			map[string]any{"name": "repo1", "volume": map[string]any{"volumeClaimSpec": vol}}}}},
	}
	if c.Has("expose") {
		spec["service"] = map[string]any{"type": "NodePort"}
	}
	if t != nil {
		sec, err := applyPGBackups(ClusterNameOf(c), path(spec, "backups", "pgbackrest"), t)
		if err != nil {
			return err
		}
		if err := applyObjects(ctx, kc, ns, []map[string]any{sec}); err != nil {
			return err
		}
	}
	cr := map[string]any{"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": ClusterNameOf(c)}, "spec": spec}
	b, _ := json.Marshal(cr)
	return waitUntil(ctx, 2*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := KubectlIn(ctx, kc, string(b), "apply", "-n", ns, "-f", "-")
		return err == nil, "", err
	})
}

// secretsName reads the users secret a CR names, which keeps the vendor
// cr.yaml's value when the cluster is renamed.
func secretsName(ctx context.Context, kc string, c *plan.Component, jsonpath string) string {
	out, err := Kubectl(ctx, kc, "-n", Namespace(c), "get", Operators[c.Keyword].Resource, ClusterNameOf(c), "-o", "jsonpath="+jsonpath)
	if err != nil || strings.TrimSpace(out) == "" {
		return ClusterNameOf(c) + "-secrets"
	}
	return strings.TrimSpace(out)
}

// DefaultPMM is anydbver's k8s-pmm default (chart 1.3.14).
const DefaultPMM = "2.42.0"

func helmEnv(kc string) []string {
	return []string{"KUBECONFIG=" + kc, "HELM_CACHE_HOME=" + filepath.Join(DataDir(), "helm", "cache"),
		"HELM_CONFIG_HOME=" + filepath.Join(DataDir(), "helm", "config"), "HELM_DATA_HOME=" + filepath.Join(DataDir(), "helm", "data")}
}

const perconaCharts = "https://percona.github.io/percona-helm-charts/"

// pmmChart returns the version of Percona's pmm chart that ships a PMM
// Server version, from the chart repository index.
func pmmChart(ctx context.Context, pmm string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, perconaCharts+"index.yaml", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	in, app := false, ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && !strings.HasPrefix(line, "  -") {
			in = strings.TrimSpace(line) == "pmm:"
			continue
		}
		if !in {
			continue
		}
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		switch {
		case strings.HasPrefix(t, "appVersion:"):
			app = strings.Trim(strings.TrimSpace(strings.TrimPrefix(t, "appVersion:")), `"`)
		case strings.HasPrefix(t, "version:") && strings.HasPrefix(line, "    v"):
			if app == pmm {
				return strings.Trim(strings.TrimSpace(strings.TrimPrefix(t, "version:")), `"`), nil
			}
		}
	}
	return "", fmt.Errorf("no pmm chart ships PMM Server %s", pmm)
}

// InstallPMM installs PMM Server with Percona's Helm chart in namespace
// monitoring, admin password secret, the default of every database.
// comps are the node's components: the operators it monitors decide the
// default version.
func InstallPMM(ctx context.Context, kc string, c *plan.Component, comps []*plan.Component) error {
	ver, err := PMMVersion(ctx, c, comps)
	if err != nil {
		return err
	}
	chart, err := pmmChart(ctx, ver)
	if err != nil {
		return err
	}
	args := []string{"upgrade", "--install", "pmm", "pmm", "--repo", perconaCharts, "--version", chart,
		"-n", PMMNamespace, "--create-namespace", "--set", "secret.pmm_password=" + PMMPassword,
		"--set", "image.tag=" + ver, "--wait", "--timeout", "10m"}
	if cpus := c.Get("cpus"); cpus != "" {
		args = append(args, "--set", "resources.limits.cpu="+cpus)
	}
	_, err = run(ctx, helmEnv(kc), "helm", args...)
	return err
}

// PMMPassword is the admin password of PMM Server on Kubernetes.
const PMMPassword = keywords.DefaultPassword

// PMMReady proves the admin logs in to PMM Server.
func PMMReady(ctx context.Context, kc string) error {
	return waitUntil(ctx, 3*time.Minute, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := Kubectl(ctx, kc, "-n", "monitoring", "exec", "pmm-0", "--", "sh", "-c",
			"P='"+strings.ReplaceAll(PMMPassword, "'", "")+"'; "+`curl -skf -u "admin:$P" https://127.0.0.1:8443/v1/server/readyz >/dev/null 2>&1 || curl -skf -u "admin:$P" https://127.0.0.1/v1/readyz >/dev/null 2>&1 || curl -skf -u "admin:$P" https://127.0.0.1:8443/v1/readyz >/dev/null`)
		return err == nil, "", err
	})
}

// deepCopyMap copies a YAML map with its nested maps and lists.
func deepCopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

func deepCopyValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return deepCopyMap(t)
	case []any:
		l := make([]any, len(t))
		for i, e := range t {
			l[i] = deepCopyValue(e)
		}
		return l
	}
	return v
}

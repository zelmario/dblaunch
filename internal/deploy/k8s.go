package deploy

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/engine"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
)

// kubeconfigOf returns the kubeconfig a k8s node's keywords use: its own
// k3d cluster, or the user's current context when the node has no k3d
// (as anydbver does).
func kubeconfigOf(s docker.Scope, n *plan.Node) string {
	for _, c := range n.Components {
		if c.Keyword == "k3d" {
			return k8s.KubeconfigPath(k8s.ClusterName(s, n.Name))
		}
	}
	return k8s.DefaultKubeconfig()
}

// k8sStepID names a component's step; operators may repeat on a node with
// different namespaces.
func k8sStepID(n *plan.Node, c *plan.Component, phase string) string {
	id := c.Keyword
	if _, ok := k8s.Operators[c.Keyword]; ok {
		id += "@" + k8s.Namespace(c)
	}
	return recipes.StepID(n.Name, id, phase)
}

// addK8sNode adds the steps of a Kubernetes node: tools, the k3d cluster,
// cert-manager and MinIO, then each operator and its database cluster.
func addK8sNode(g *engine.Graph, n *plan.Node, o Options) error {
	const tools = "k8s/tools"
	if !g.Has(tools) {
		g.Add(engine.Step{ID: tools, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error { return k8s.EnsureTools(ctx) }})
	}
	kc := kubeconfigOf(o.Scope, n)
	boot := recipes.BootStep(n.Name)
	bootDeps := []string{tools}
	for _, c := range n.Components {
		if c.Keyword != "k3d" {
			continue
		}
		opts := k8s.ClusterOptions{Version: c.Spec, CPUs: c.Get("cpus"), StoragePath: c.Get("storage-path"),
			HostAlias: c.Get("host-alias"), IngressType: c.Get("ingress-type"), Ingress: c.Get("ingress")}
		if opts.CPUs == "" {
			opts.CPUs = o.CPUs
		}
		if v := c.Get("nodes"); v != "" {
			nn, err := strconv.Atoi(v)
			if err != nil || nn < 1 {
				return fmt.Errorf("%s: k3d:nodes=%s: want a positive number", n.Name, v)
			}
			opts.Nodes = nn
		}
		opts.RegistryCache = c.Get("registry-cache")
		if rc := opts.RegistryCache; rc != "" && !strings.HasPrefix(rc, "http://") && !strings.HasPrefix(rc, "https://") {
			opts.RegistryCache = "http://" + rc
		}
		create := recipes.StepID(n.Name, "k3d", "create")
		g.Add(engine.Step{ID: create, Node: n.Name, Deps: []string{tools, "namespace/network"}, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error { return k8s.CreateCluster(ctx, o.Scope, n.Name, opts) }})
		if opts.IngressType != "" && opts.IngressType != "traefik" {
			g.Add(engine.Step{ID: recipes.StepID(n.Name, "k3d", "ingress"), Node: n.Name, Deps: []string{create}, Timeout: 10 * time.Minute,
				Run: func(ctx context.Context) error { return k8s.InstallIngress(ctx, kc, opts) }})
		}
		bootDeps = []string{create}
	}
	g.Add(engine.Step{ID: boot, Node: n.Name, Deps: bootDeps, Run: func(context.Context) error { return nil }})

	infra := []string{boot}
	pmm := "" // the k8s-pmm step: operators wait for it to wire PMM in
	for _, c := range n.Components {
		c := c
		switch c.Keyword {
		case "cert-manager":
			id := k8sStepID(n, c, "install")
			g.Add(engine.Step{ID: id, Node: n.Name, Deps: []string{boot}, Timeout: 10 * time.Minute,
				Run: func(ctx context.Context) error { return k8s.InstallCertManager(ctx, kc, c) }})
			infra = append(infra, id)
		case "k8s-pmm":
			id := k8sStepID(n, c, "install")
			g.Add(engine.Step{ID: id, Node: n.Name, Deps: []string{boot}, Timeout: 15 * time.Minute,
				Run: func(ctx context.Context) error {
					if err := k8s.InstallPMM(ctx, kc, c, n.Components); err != nil {
						return err
					}
					return k8s.PMMReady(ctx, kc)
				}})
			pmm = id
		case "k8s-pmm-ha":
			id := k8sStepID(n, c, "install")
			g.Add(engine.Step{ID: id, Node: n.Name, Deps: []string{boot}, Timeout: 45 * time.Minute,
				Run: func(ctx context.Context) error { return k8s.InstallPMMHA(ctx, kc, c) }})
		case "k8s-minio":
			id := k8sStepID(n, c, "install")
			g.Add(engine.Step{ID: id, Node: n.Name, Deps: []string{boot}, Timeout: 10 * time.Minute,
				Run: func(ctx context.Context) error { return k8s.InstallMinIO(ctx, kc, c) }})
			infra = append(infra, id)
		}
	}
	prev := ""
	for _, c := range n.Components {
		c := c
		switch c.Keyword {
		case "k3d", "cert-manager", "k8s-minio", "k8s-pmm", "k8s-pmm-ha", "everest":
			continue
		}
		if _, ok := k8s.Operators[c.Keyword]; !ok {
			return fmt.Errorf("%s: %s is not supported by this build yet", n.Name, c.Keyword)
		}
		t, err := k8sTarget(n, c)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", n.Name, c.Keyword, err)
		}
		var primary *plan.Component
		if c.Has("standby") {
			if c.Keyword != "percona-postgresql-operator" {
				return fmt.Errorf("%s: %s: standby applies to k8s-pg only", n.Name, c.Keyword)
			}
			if primary = standbySource(n, c); primary == nil {
				return fmt.Errorf("%s: k8s-pg,standby needs a k8s-pg without standby on the node to follow", n.Name)
			}
			if t == nil {
				return fmt.Errorf("%s: k8s-pg,standby reads its primary's backup repository: add k8s-minio to the node, or s3=", n.Name)
			}
		}
		if c.Has("helm") {
			if _, ok := k8s.HelmCharts(c.Keyword); !ok {
				return fmt.Errorf("%s: %s,helm: this operator has no Helm chart", n.Name, c.Keyword)
			}
		}
		install := k8sStepID(n, c, "install")
		deps := append([]string(nil), infra...)
		if c.Keyword == "percona-postgresql-operator" || c.Keyword == "cloudnative-pg-operator" || c.Keyword == "crunchy-postgres-operator" {
			// They make their own certificates: no need to wait for
			// cert-manager.
			deps = []string{boot}
			for _, d := range infra {
				if d != boot && !isCertManagerStep(d) {
					deps = append(deps, d)
				}
			}
		}
		if prev != "" {
			// Operators share CRDs and cluster roles: apply one at a time.
			deps = append(deps, prev)
		}
		if primary != nil {
			// The standby restores from the primary's first full backup.
			deps = append(deps, k8sStepID(n, primary, "ready"))
		}
		monitored := pmm != "" && k8s.PMMMonitored(c)
		if monitored {
			// The PMM credential is made through PMM's API before the CR.
			deps = append(deps, pmm)
		}
		g.Add(engine.Step{ID: install, Node: n.Name, Deps: deps, Timeout: 15 * time.Minute,
			Run: func(ctx context.Context) error { return k8s.InstallOperator(ctx, kc, c, t, monitored) }})
		g.Add(engine.Step{ID: k8sStepID(n, c, "ready"), Node: n.Name, Deps: []string{install}, Timeout: 45 * time.Minute,
			Run: func(ctx context.Context) error {
				// Three operators on a loaded 8 CPU laptop took 17 to 19
				// minutes, with kubelet restarting the operators on failed
				// liveness probes; 20 minutes was too tight.
				if err := k8s.WaitReady(ctx, kc, c, 35*time.Minute); err != nil {
					return err
				}
				if t != nil && !c.Has("standby") && (c.Keyword == "percona-postgresql-operator" || c.Keyword == "crunchy-postgres-operator") {
					if err := k8s.WaitInitialBackup(ctx, kc, c, 10*time.Minute); err != nil {
						return err
					}
				}
				if err := k8s.Query(ctx, kc, c); err != nil {
					return err
				}
				if monitored {
					return k8s.WaitPMMServices(ctx, kc, c, 10*time.Minute)
				}
				return nil
			}})
		if c.Get("sql") != "" {
			g.Add(engine.Step{ID: k8sStepID(n, c, "sql"), Node: n.Name, Deps: []string{k8sStepID(n, c, "ready")}, Timeout: 30 * time.Minute,
				Run: func(ctx context.Context) error { return k8s.LoadSQL(ctx, kc, o.Scope, c) }})
		}
		prev = install
	}
	return nil
}

type k8sCheck struct {
	comp, name string
	run        func(context.Context) error
	timeout    time.Duration // 0: the default of verify
}

// k8sChecks are the verify checks of a Kubernetes node.
func k8sChecks(s docker.Scope, n *plan.Node) []k8sCheck {
	kc := kubeconfigOf(s, n)
	var out []k8sCheck
	pmm := false
	for _, c := range n.Components {
		pmm = pmm || c.Keyword == "k8s-pmm"
	}
	for _, c := range n.Components {
		c := c
		switch c.Keyword {
		case "k3d":
			out = append(out, k8sCheck{c.Keyword, "every Kubernetes node is Ready", func(ctx context.Context) error {
				_, err := k8s.Kubectl(ctx, kc, "wait", "--for=condition=Ready", "node", "--all", "--timeout=30s")
				return err
			}, 0})
			if rc := c.Get("registry-cache"); rc != "" {
				if !strings.HasPrefix(rc, "http://") && !strings.HasPrefix(rc, "https://") {
					rc = "http://" + rc
				}
				out = append(out, k8sCheck{c.Keyword, "k3s pulled docker.io images through " + rc, func(ctx context.Context) error {
					return k8s.RegistryCacheCheck(ctx, s, rc)
				}, 0})
			}
		case "cert-manager":
			out = append(out, k8sCheck{c.Keyword, "cert-manager deployments are available", func(ctx context.Context) error {
				_, err := k8s.Kubectl(ctx, kc, "-n", "cert-manager", "wait", "--for=condition=Available", "deployment", "--all", "--timeout=30s")
				return err
			}, 0})
		case "k8s-pmm":
			out = append(out, k8sCheck{c.Keyword, "admin logs in to PMM Server", func(ctx context.Context) error {
				return k8s.PMMReady(ctx, kc)
			}, 0})
		case "k8s-minio":
			out = append(out, k8sCheck{c.Keyword, "MinIO serves bucket operator-testing", func(ctx context.Context) error {
				return k8s.MinIOReady(ctx, kc)
			}, 0})
		case "everest":
			out = append(out, k8sCheck{c.Keyword, "admin logs in to Everest and reads its version", func(ctx context.Context) error {
				_, err := k8s.EverestCheck(ctx, kc)
				return err
			}, 0})
		case "k8s-pmm-ha":
			out = append(out, k8sCheck{c.Keyword, "every PMM HA replica is ready and admin logs in through HAProxy", func(ctx context.Context) error {
				return k8s.PMMHAReady(ctx, kc, c)
			}, 0})
		default:
			if _, ok := k8s.Operators[c.Keyword]; !ok {
				continue
			}
			ns, name := k8s.Namespace(c), k8s.ClusterNameOf(c)
			out = append(out, k8sCheck{c.Keyword, fmt.Sprintf("%s in %s is ready and answers a query%s", name, ns, dbVersionNote(c)), func(ctx context.Context) error {
				if err := k8s.WaitReady(ctx, kc, c, 30*time.Second); err != nil {
					return err
				}
				return k8s.Query(ctx, kc, c)
			}, 0})
			if pmm && k8s.PMMMonitored(c) {
				out = append(out, k8sCheck{c.Keyword, fmt.Sprintf("PMM Server lists the services of %s in %s", name, ns), func(ctx context.Context) error {
					return k8s.WaitPMMServices(ctx, kc, c, 2*time.Minute)
				}, 3 * time.Minute})
			}
			t, err := k8sTarget(n, c)
			switch {
			case err != nil:
			case c.Has("standby"):
				if p := standbySource(n, c); p != nil {
					out = append(out, k8sCheck{c.Keyword, fmt.Sprintf("standby %s in %s replays a row written on %s in %s", name, ns, k8s.ClusterNameOf(p), k8s.Namespace(p)),
						func(ctx context.Context) error { return k8s.StandbyCheck(ctx, kc, p, c) }, 5 * time.Minute})
				}
			case t != nil && c.Keyword != "cloudnative-pg-operator" && c.Keyword != "percona-server-mysql-operator":
				where := "MinIO bucket " + t.Bucket
				if !t.MinIO {
					where = t.Endpoint() + "/" + t.Bucket
				}
				out = append(out, k8sCheck{c.Keyword, fmt.Sprintf("a backup of %s in %s reaches %s", name, ns, where),
					func(ctx context.Context) error { return k8s.BackupCheck(ctx, kc, c, t) }, 30 * time.Minute})
			}
		}
	}
	return out
}

// k8sTarget is where an operator component sends backups: s3=, else the
// node's k8s-minio. A PostgreSQL cluster gets its own repository path in
// the bucket; a standby reads its primary's.
func k8sTarget(n *plan.Node, c *plan.Component) (*k8s.S3Target, error) {
	var minio *plan.Component
	for _, m := range n.Components {
		if m.Keyword == "k8s-minio" {
			minio = m
		}
	}
	if !c.Has("s3") && !c.Has("bucket") &&
		(c.Keyword == "cloudnative-pg-operator" || c.Keyword == "percona-server-mysql-operator") {
		// k8s-minio implies backups only for the operators that wire
		// them. These deploy without backups, as with anydbver; s3= or
		// bucket= on them is refused by the installer.
		return nil, nil
	}
	t, err := k8s.TargetFor(c, minio)
	if t == nil || err != nil {
		return t, err
	}
	switch c.Keyword {
	case "percona-postgresql-operator", "crunchy-postgres-operator":
		src := c
		if c.Has("standby") {
			if p := standbySource(n, c); p != nil {
				src = p
			}
		}
		t.RepoPath = k8s.PGRepoPath(k8s.Namespace(src), k8s.ClusterNameOf(src))
	}
	return t, nil
}

// standbySource is the k8s-pg cluster a standby follows: the first k8s-pg
// on the node without standby.
func standbySource(n *plan.Node, c *plan.Component) *plan.Component {
	for _, m := range n.Components {
		if m.Keyword == c.Keyword && !m.Has("standby") {
			return m
		}
	}
	return nil
}

func isCertManagerStep(id string) bool { return strings.Contains(id, "/cert-manager/") }

func dbVersionNote(c *plan.Component) string {
	if v := c.Get("db-version"); v != "" {
		return ", and runs " + v
	}
	return ""
}

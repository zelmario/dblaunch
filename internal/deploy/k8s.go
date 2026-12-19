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
		for _, unsupported := range []string{"registry-cache"} {
			if c.Get(unsupported) != "" {
				return fmt.Errorf("%s: k3d:%s= is not supported by this build yet", n.Name, unsupported)
			}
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
					if err := k8s.InstallPMM(ctx, kc, c); err != nil {
						return err
					}
					return k8s.PMMReady(ctx, kc)
				}})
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
		case "k3d", "cert-manager", "k8s-minio", "k8s-pmm":
			continue
		}
		if _, ok := k8s.Operators[c.Keyword]; !ok {
			return fmt.Errorf("%s: %s is not supported by this build yet", n.Name, c.Keyword)
		}
		if c.Has("standby") {
			return fmt.Errorf("%s: %s,standby is not supported by this build yet (it needs the backup repository on k8s-minio)", n.Name, c.Keyword)
		}
		if c.Get("s3") != "" || c.Get("bucket") != "" {
			return fmt.Errorf("%s: %s backups to S3 are not supported by this build yet", n.Name, c.Keyword)
		}
		if c.Has("helm") {
			return fmt.Errorf("%s: %s,helm is not supported by this build yet (drop helm to install the operator bundle)", n.Name, c.Keyword)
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
		g.Add(engine.Step{ID: install, Node: n.Name, Deps: deps, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error { return k8s.InstallOperator(ctx, kc, c) }})
		g.Add(engine.Step{ID: k8sStepID(n, c, "ready"), Node: n.Name, Deps: []string{install}, Timeout: 25 * time.Minute,
			Run: func(ctx context.Context) error {
				if err := k8s.WaitReady(ctx, kc, c, 20*time.Minute); err != nil {
					return err
				}
				return k8s.Query(ctx, kc, c)
			}})
		prev = install
	}
	return nil
}

type k8sCheck struct {
	comp, name string
	run        func(context.Context) error
}

// k8sChecks are the verify checks of a Kubernetes node.
func k8sChecks(s docker.Scope, n *plan.Node) []k8sCheck {
	kc := kubeconfigOf(s, n)
	var out []k8sCheck
	for _, c := range n.Components {
		c := c
		switch c.Keyword {
		case "k3d":
			out = append(out, k8sCheck{c.Keyword, "every Kubernetes node is Ready", func(ctx context.Context) error {
				_, err := k8s.Kubectl(ctx, kc, "wait", "--for=condition=Ready", "node", "--all", "--timeout=30s")
				return err
			}})
		case "cert-manager":
			out = append(out, k8sCheck{c.Keyword, "cert-manager deployments are available", func(ctx context.Context) error {
				_, err := k8s.Kubectl(ctx, kc, "-n", "cert-manager", "wait", "--for=condition=Available", "deployment", "--all", "--timeout=30s")
				return err
			}})
		case "k8s-pmm":
			out = append(out, k8sCheck{c.Keyword, "admin logs in to PMM Server", func(ctx context.Context) error {
				return k8s.PMMReady(ctx, kc)
			}})
		case "k8s-minio":
			out = append(out, k8sCheck{c.Keyword, "MinIO serves bucket operator-testing", func(ctx context.Context) error {
				return k8s.MinIOReady(ctx, kc)
			}})
		default:
			if _, ok := k8s.Operators[c.Keyword]; !ok {
				continue
			}
			ns, name := k8s.Namespace(c), k8s.ClusterNameOf(c)
			out = append(out, k8sCheck{c.Keyword, fmt.Sprintf("%s in %s is ready and answers a query", name, ns), func(ctx context.Context) error {
				if err := k8s.WaitReady(ctx, kc, c, 30*time.Second); err != nil {
					return err
				}
				return k8s.Query(ctx, kc, c)
			}})
		}
	}
	return out
}

func isCertManagerStep(id string) bool { return strings.Contains(id, "/cert-manager/") }

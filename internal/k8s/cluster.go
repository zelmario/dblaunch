package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
)

// ClusterName is the k3d cluster of a node: the node's container name,
// cut to 32 characters (k3d's limit for usable host names) with a hash
// suffix when longer.
func ClusterName(s docker.Scope, node string) string {
	n := s.Container(node)
	if len(n) <= 32 {
		return n
	}
	h := sha256.Sum256([]byte(n))
	return strings.TrimRight(n[:25], "-.") + "-" + hex.EncodeToString(h[:])[:6]
}

// KubeconfigPath is the kubeconfig dbLaunch writes for a cluster.
func KubeconfigPath(cluster string) string {
	return filepath.Join(DataDir(), "k8s", cluster+".kubeconfig")
}

// ClusterOptions are the k3d keyword's options.
type ClusterOptions struct {
	Version     string // rancher/k3s tag, empty or latest for k3d's default
	Nodes       int    // servers plus agents; default 3
	CPUs        string
	StoragePath string
	HostAlias   string // ip:name|name|..., as in anydbver
	// IngressType nginx or nginxinc replaces Traefik with that controller,
	// its HTTPS port published on the host at Ingress (default 443).
	IngressType string
	Ingress     string
}

// registry mirrors: one pull-through cache per upstream registry, shared
// by every cluster of this host, so repeat deploys pull images over the
// Docker network instead of the internet.
var mirrors = []struct{ name, host, upstream string }{
	{"dblaunch-mirror-docker-io", "docker.io", "https://registry-1.docker.io"},
	{"dblaunch-mirror-quay-io", "quay.io", "https://quay.io"},
	{"dblaunch-mirror-ghcr-io", "ghcr.io", "https://ghcr.io"},
	{"dblaunch-mirror-registry-k8s-io", "registry.k8s.io", "https://registry.k8s.io"},
	{"dblaunch-mirror-crunchydata", "registry.developers.crunchydata.com", "https://registry.developers.crunchydata.com"},
}

// ensureMirrors starts the namespace's registry caches on its network.
// The containers belong to the namespace (destroy removes them with it),
// but their storage is a named volume shared by every namespace, so the
// cache outlives them. Failures only cost speed: k3d then pulls from the
// registries directly.
func ensureMirrors(ctx context.Context, s docker.Scope) (string, error) {
	var b strings.Builder
	b.WriteString("mirrors:\n")
	for _, m := range mirrors {
		name := s.Container(strings.TrimPrefix(m.name, "dblaunch-"))
		out, _ := docker.Run(ctx, "ps", "-a", "-q", "--filter", "name=^"+name+"$")
		if strings.TrimSpace(out) == "" {
			args := []string{"run", "-d", "--name", name, "--network", s.Network(),
				"-v", m.name + ":/var/lib/registry",
				"-e", "REGISTRY_PROXY_REMOTEURL=" + m.upstream}
			for k, v := range s.Labels("", "registry-mirror", "") {
				args = append(args, "--label", k+"="+v)
			}
			if _, err := docker.Run(ctx, append(args, "registry:2")...); err != nil {
				return "", err
			}
		} else {
			_, _ = docker.Run(ctx, "start", name)
		}
		fmt.Fprintf(&b, "  %q:\n    endpoint:\n      - http://%s:5000\n", m.host, name)
	}
	dir := filepath.Join(DataDir(), "k8s")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f := filepath.Join(dir, s.Network()+"-registries.yaml")
	return f, os.WriteFile(f, []byte(b.String()), 0o644)
}

// CreateCluster creates a k3d cluster on the namespace network and writes
// its kubeconfig. As k3d does by default (and anydbver users rely on), it
// also merges the cluster into ~/.kube/config and switches to it.
func CreateCluster(ctx context.Context, s docker.Scope, node string, o ClusterOptions) error {
	name := ClusterName(s, node)
	// A cluster of a previous deploy of this namespace goes first.
	_, _ = run(ctx, nil, "k3d", "cluster", "delete", name)
	if o.Nodes <= 0 {
		o.Nodes = 3
	}
	args := []string{"cluster", "create", name, "--network", s.Network(),
		"--agents", strconv.Itoa(o.Nodes - 1), "--wait", "--timeout", "300s",
		"--kubeconfig-update-default", "--kubeconfig-switch-context"}
	if o.Version != "" && o.Version != "latest" {
		args = append(args, "--image", "rancher/k3s:"+o.Version)
	}
	// Labels let docker-level cleanup (destroy, deploy without --keep)
	// find the cluster's containers.
	for k, v := range map[string]string{docker.LabelUser: s.User, docker.LabelNamespace: s.Namespace, docker.LabelNode: node, docker.LabelProvider: "k8s"} {
		args = append(args, "--runtime-label", k+"="+v+"@server:*;agent:*;loadbalancer")
	}
	// Test hosts run with full disks: do not evict pods for it.
	for _, f := range []string{"server:*", "agent:*"} {
		args = append(args,
			"--k3s-arg", "--kubelet-arg=eviction-hard=imagefs.available<1%,nodefs.available<1%@"+f,
			"--k3s-arg", "--kubelet-arg=eviction-minimum-reclaim=imagefs.available=1%,nodefs.available=1%@"+f)
	}
	if o.StoragePath != "" {
		args = append(args, "--volume", o.StoragePath+":/var/lib/rancher/k3s/storage@all")
	}
	if o.HostAlias != "" {
		// ip:name|name|... becomes one --host-alias ip:name,name,...
		args = append(args, "--host-alias", strings.ReplaceAll(o.HostAlias, "|", ","))
	}
	if o.IngressType != "" && o.IngressType != "traefik" {
		port := o.Ingress
		if port == "" {
			port = "443"
		}
		args = append(args, "--k3s-arg", "--disable=traefik@server:0", "-p", port+":"+port+"@loadbalancer")
	}
	if reg, err := ensureMirrors(ctx, s); err == nil {
		args = append(args, "--registry-config", reg)
	}
	if _, err := run(ctx, nil, "k3d", args...); err != nil {
		return err
	}
	if o.CPUs != "" {
		out, _ := docker.Run(ctx, "ps", "-q", "--filter", "label=k3d.cluster="+name, "--filter", "label=k3d.role")
		for _, id := range strings.Fields(out) {
			if _, err := docker.Run(ctx, "update", "--cpus", o.CPUs, id); err != nil {
				return err
			}
		}
	}
	return WriteKubeconfig(ctx, name)
}

// WriteKubeconfig writes the kubeconfig of a cluster to KubeconfigPath.
func WriteKubeconfig(ctx context.Context, name string) error {
	out, err := run(ctx, nil, "k3d", "kubeconfig", "get", name)
	if err != nil {
		return err
	}
	p := KubeconfigPath(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(out), 0o600)
}

// DeleteClusters removes every k3d cluster of a namespace, with its
// volumes and kubeconfig entries. Without the k3d binary there is nothing
// dbLaunch created to delete.
func DeleteClusters(ctx context.Context, s docker.Scope) error {
	if _, err := os.Stat(Bin("k3d")); err != nil {
		return nil
	}
	out, err := docker.Run(ctx, "ps", "-a", "--format", `{{.Label "k3d.cluster"}}`,
		"--filter", "label="+docker.LabelUser+"="+s.User,
		"--filter", "label="+docker.LabelNamespace+"="+s.Namespace,
		"--filter", "label=k3d.cluster")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range strings.Fields(out) {
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, err := run(ctx, nil, "k3d", "cluster", "delete", name); err != nil {
			return err
		}
		_ = os.Remove(KubeconfigPath(name))
	}
	return nil
}

// Kubectl runs kubectl against a kubeconfig.
func Kubectl(ctx context.Context, kubeconfig string, args ...string) (string, error) {
	return run(ctx, []string{"KUBECONFIG=" + kubeconfig}, "kubectl", args...)
}

// KubectlIn runs kubectl with stdin.
func KubectlIn(ctx context.Context, kubeconfig, stdin string, args ...string) (string, error) {
	return runIn(ctx, []string{"KUBECONFIG=" + kubeconfig}, stdin, "kubectl", args...)
}

// DefaultKubeconfig is the user's kubeconfig, for operator keywords on a
// node without k3d (anydbver uses the current context then).
func DefaultKubeconfig() string {
	if k := os.Getenv("KUBECONFIG"); k != "" {
		return k
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".kube", "config")
}

// waitUntil polls f every interval until it returns true or the timeout
// passes; the last detail goes into the error.
func waitUntil(ctx context.Context, timeout, interval time.Duration, f func(context.Context) (bool, string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		ok, detail, err := f(ctx)
		if err != nil && ctx.Err() == nil {
			last = err.Error()
		} else if ok {
			return nil
		} else if detail != "" {
			last = detail
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("not ready after %s: %s", timeout, last)
		case <-time.After(interval):
		}
	}
}

// InstallIngress installs the ingress controller of k3d:ingress-type=.
func InstallIngress(ctx context.Context, kc string, o ClusterOptions) error {
	port := o.Ingress
	if port == "" {
		port = "443"
	}
	var args []string
	switch o.IngressType {
	case "", "traefik":
		return nil
	case "nginx":
		args = []string{"upgrade", "--install", "ingress-nginx", "ingress-nginx", "--repo", "https://kubernetes.github.io/ingress-nginx",
			"-n", "ingress-nginx", "--create-namespace", "--set", "controller.service.ports.https=" + port}
	case "nginxinc":
		args = []string{"upgrade", "--install", "nginx-ingress", "oci://ghcr.io/nginx/charts/nginx-ingress",
			"-n", "nginx-ingress", "--create-namespace", "--set", "controller.service.httpsPort.port=" + port}
	default:
		return fmt.Errorf("k3d:ingress-type=%s: want nginx, nginxinc or traefik", o.IngressType)
	}
	_, err := run(ctx, helmEnv(kc), "helm", append(args, "--wait", "--timeout", "5m")...)
	return err
}

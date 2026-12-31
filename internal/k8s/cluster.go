package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	// RegistryCache is a registry mirror for docker.io (http://host:port),
	// tried before dbLaunch's own cache, as anydbver's registry-cache=.
	RegistryCache string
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
func ensureMirrors(ctx context.Context, s docker.Scope, cache string) (string, error) {
	var b strings.Builder
	b.WriteString("mirrors:\n")
	for _, m := range mirrors {
		if cache != "" && m.host == "docker.io" {
			fmt.Fprintf(&b, "  %q:\n    endpoint:\n      - %s\n      - http://%s:5000\n", m.host, cache,
				s.Container(strings.TrimPrefix(m.name, "dblaunch-")))
		}
		name := s.Container(strings.TrimPrefix(m.name, "dblaunch-"))
		out, _ := docker.Run(ctx, "ps", "-a", "-q", "--filter", "name=^"+name+"$")
		if strings.TrimSpace(out) == "" {
			args := []string{"run", "-d", "--name", name, "--network", s.Network(),
				"-v", m.name + ":/var/lib/registry",
				"-e", "REGISTRY_PROXY_REMOTEURL=" + m.upstream,
				// HTTP/1.1 upstream: ghcr.io resets long HTTP/2 blob
				// streams (PROTOCOL_ERROR), and the pull starts over.
				"-e", "GODEBUG=http2client=0"}
			for k, v := range s.Labels("", "registry-mirror", "") {
				args = append(args, "--label", k+"="+v)
			}
			if _, err := docker.Run(ctx, append(args, "registry:2")...); err != nil {
				return "", err
			}
		} else {
			_, _ = docker.Run(ctx, "start", name)
		}
		if cache == "" || m.host != "docker.io" {
			fmt.Fprintf(&b, "  %q:\n    endpoint:\n      - http://%s:5000\n", m.host, name)
		}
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
	// anydbver names its k3d clusters the same way: never delete one.
	if err := docker.NameFree(ctx, "k3d-"+name+"-server-0"); err != nil {
		return fmt.Errorf("k3d cluster %s already exists and is not dbLaunch's: deploy with another namespace (-n)", name)
	}
	// A cluster of a previous deploy of this namespace goes first.
	_, _ = run(ctx, nil, "k3d", "cluster", "delete", name)
	if o.Nodes <= 0 {
		o.Nodes = 3
	}
	args := []string{"cluster", "create", name, "--network", s.Network(),
		"--agents", strconv.Itoa(o.Nodes - 1), "--wait", "--timeout", "300s",
		"--kubeconfig-update-default", "--kubeconfig-switch-context",
		// k3d's rollback deletes the node that failed with its log: keep
		// it, read why, then delete the cluster ourselves.
		"--no-rollback"}
	if o.Version != "" && o.Version != "latest" {
		args = append(args, "--image", "rancher/k3s:"+o.Version)
	} else if cg, _ := docker.Run(ctx, "info", "-f", "{{.CgroupVersion}}"); strings.TrimSpace(cg) == "1" {
		// k3d's default k3s (v1.35 with k3d 5.9) refuses to run its kubelet
		// on a cgroup v1 host, as some lab hosts still are. v1.31 runs there.
		args = append(args, "--image", "rancher/k3s:"+K3sCgroupV1)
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
	reg, err := ensureMirrors(ctx, s, o.RegistryCache)
	if err != nil && o.RegistryCache != "" {
		// Without dbLaunch's caches, registry-cache= still applies.
		reg = filepath.Join(DataDir(), "k8s", s.Network()+"-registries.yaml")
		err = os.WriteFile(reg, []byte(fmt.Sprintf("mirrors:\n  \"docker.io\":\n    endpoint:\n      - %s\n", o.RegistryCache)), 0o644)
	}
	if err == nil {
		args = append(args, "--registry-config", reg)
	}
	raiseInotify(ctx)
	if _, err := run(ctx, nil, "k3d", args...); err != nil {
		why := failedNodes(ctx, name)
		_, _ = run(ctx, nil, "k3d", "cluster", "delete", name)
		return fmt.Errorf("%w%s", err, why)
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
	if from, to := reachableServer(out); to != "" {
		out = strings.ReplaceAll(out, from, to)
		// k3d merged the same address into the default kubeconfig.
		_, _ = run(ctx, nil, "kubectl", "config", "set-cluster", "k3d-"+name, "--server="+to)
	}
	p := KubeconfigPath(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(out), 0o600)
}

// reachableServer checks the API address k3d wrote. With Docker Desktop
// k3d writes host.docker.internal, which on a laptop on a VPN resolved to
// an address that did not answer, while the published port answered on
// 127.0.0.1 (the API certificate covers it). It returns the old and new
// server URLs when the address must change, and "" otherwise.
func reachableServer(kubeconfig string) (from, to string) {
	for _, line := range strings.Split(kubeconfig, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "server: https://") {
			continue
		}
		from = strings.TrimPrefix(line, "server: ")
		host, port, err := net.SplitHostPort(strings.TrimPrefix(from, "https://"))
		if err != nil || host == "127.0.0.1" || host == "localhost" {
			return "", ""
		}
		if dialOK(net.JoinHostPort(host, port)) || !dialOK(net.JoinHostPort("127.0.0.1", port)) {
			return "", ""
		}
		return from, "https://" + net.JoinHostPort("127.0.0.1", port)
	}
	return "", ""
}

func dialOK(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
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
		stopPortForward(KubeconfigPath(name))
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
		var stop *stopError
		if errors.As(err, &stop) {
			return stop.err
		}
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

// RegistryCacheCheck proves k3s pulled docker.io images through the
// registry-cache: the cache's catalog lists the rancher/ images k3s runs.
func RegistryCacheCheck(ctx context.Context, s docker.Scope, cache string) error {
	u := strings.TrimSuffix(cache, "/") + "/v2/_catalog?n=1000"
	return waitUntil(ctx, 30*time.Second, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		out := ""
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				out = string(b)
			}
		}
		if out == "" {
			// The cache may answer only on the namespace network.
			o, err := docker.Run(ctx, "run", "--rm", "--network", s.Network(), "docker.io/curlimages/curl:latest", "-sf", u)
			if err != nil {
				return false, "", err
			}
			out = o
		}
		if strings.Contains(out, "rancher/") {
			return true, "", nil
		}
		return false, "the catalog of " + cache + " lists no rancher/ image: " + strings.TrimSpace(out), nil
	})
}

// stopError ends a waitUntil at once: the state is final, not pending.
type stopError struct{ err error }

func (e *stopError) Error() string { return e.err.Error() }

func stop(err error) error { return &stopError{err} }

// raiseInotify raises the host's inotify limits to what k3d needs, as
// sysctl would, and never lowers them. Every k3s node and pod container runs
// as root on the host, and they share root's inotify instances: with the
// common default of 128, a host that runs anything else leaves too few, and
// k3s 1.35 agents exit at start with "failed to create image import
// watcher: too many open files". Docker is root, so a privileged container
// can write the setting without sudo. Best effort: rootless Docker cannot,
// and the error of a failed node then says how to raise it by hand.
func raiseInotify(ctx context.Context) {
	_, _ = docker.Run(ctx, "run", "--rm", "--privileged", "--entrypoint", "sh", "registry:2", "-c",
		`raise() { [ "$(cat $1)" -ge $2 ] 2>/dev/null || echo $2 > $1; }
raise /proc/sys/fs/inotify/max_user_instances 512
raise /proc/sys/fs/inotify/max_user_watches 524288`)
}

// failedNodes returns the last error lines of the k3d nodes of a cluster
// that are not running, and a hint when they ran out of inotify instances.
func failedNodes(ctx context.Context, cluster string) string {
	out, _ := docker.Run(ctx, "ps", "-a", "--filter", "label=k3d.cluster="+cluster,
		"--format", "{{.Names}}\t{{.Status}}")
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(line, "\t", 2)
		if len(f) != 2 || strings.HasPrefix(f[1], "Up") {
			continue
		}
		logs, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "200", f[0]).CombinedOutput()
		if lines := errorLines(string(logs), 8); len(lines) > 0 {
			fmt.Fprintf(&b, "\n%s (%s) logged:\n  %s", f[0], f[1], strings.Join(lines, "\n  "))
		}
	}
	if strings.Contains(b.String(), "too many open files") {
		b.WriteString("\nThe host ran out of inotify instances. Raise the limit and deploy again:" +
			"\n  sudo sysctl fs.inotify.max_user_instances=1024 fs.inotify.max_user_watches=524288")
	}
	return b.String()
}

// stamp matches the timestamps of k3s and klog lines.
var stamp = regexp.MustCompile(`time="[^"]*"|^[EWIF]\d{4} [0-9:.]+`)

// errorLines returns the last n distinct lines of a k3s log that report
// an error. A node that restarts logs the same error each time.
func errorLines(log string, n int) []string {
	var keep []string
	seen := map[string]bool{}
	for _, l := range strings.Split(log, "\n") {
		if key := stamp.ReplaceAllString(l, ""); seen[key] {
			continue
		} else {
			seen[key] = true
		}
		low := strings.ToLower(l)
		if strings.Contains(low, "level=fatal") || strings.Contains(low, "level=error") ||
			strings.HasPrefix(l, "E") && len(l) > 5 && l[1] >= '0' && l[1] <= '9' ||
			strings.Contains(low, "too many open files") || strings.Contains(low, "panic:") {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	if len(keep) > n {
		keep = keep[len(keep)-n:]
	}
	return keep
}

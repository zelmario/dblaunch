package k8s

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zelmario/dblaunch/internal/plan"
)

// DefaultPMMHA is anydbver's k8s-pmm-ha chart version.
const DefaultPMMHA = "1.4.1"

// pmmHASmall is dbLaunch's size=small: the same topology with requests
// and volumes cut so it schedules on a test host.
var pmmHASmall = map[string]any{
	"pmmResources": map[string]any{
		"requests": map[string]any{"memory": "1Gi", "cpu": "250m"},
		"limits":   map[string]any{"memory": "3Gi", "cpu": "2"},
	},
	"storage": map[string]any{"size": "5Gi"},
	"clickhouse": map[string]any{
		"resources": map[string]any{
			"requests": map[string]any{"memory": "512Mi", "cpu": "250m"},
			"limits":   map[string]any{"memory": "3Gi", "cpu": "2"},
		},
		"storage": map[string]any{"size": "5Gi"},
	},
	"victoriaMetrics": map[string]any{
		"vmselect":  map[string]any{"resources": map[string]any{"requests": map[string]any{"memory": "128Mi", "cpu": "50m"}}},
		"vminsert":  map[string]any{"resources": map[string]any{"requests": map[string]any{"memory": "128Mi", "cpu": "50m"}}},
		"vmagent":   map[string]any{"resources": map[string]any{"requests": map[string]any{"memory": "128Mi", "cpu": "50m"}}},
		"vmstorage": map[string]any{"resources": map[string]any{"requests": map[string]any{"memory": "256Mi", "cpu": "100m"}}, "storageSize": "5Gi"},
	},
}

// PMMHANamespace is the namespace of k8s-pmm-ha.
func PMMHANamespace(c *plan.Component) string {
	if ns := c.Get("namespace"); ns != "" && ns != "default" {
		return ns
	}
	return "pmm"
}

func randomPassword() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// InstallPMMHA installs PMM in high availability with Percona's
// pmm-ha-dependencies and pmm-ha charts, as anydbver does, waits for
// every replica, and starts a port-forward of the HAProxy service to host
// port 8443.
func InstallPMMHA(ctx context.Context, kc string, c *plan.Component) error {
	ns := PMMHANamespace(c)
	ver := version(c, DefaultPMMHA)
	replicas := c.Get("replicas")
	if n, err := strconv.Atoi(replicas); err != nil || n < 1 {
		return fmt.Errorf("k8s-pmm-ha:replicas=%s: want a positive number", replicas)
	}
	env := helmEnv(kc)
	if _, err := run(ctx, env, "helm", "upgrade", "--install", "pmm-operators", "pmm-ha-dependencies", "--repo", perconaCharts,
		"--version", c.Get("deps"), "-n", ns, "--create-namespace", "--wait", "--timeout", "10m"); err != nil {
		return err
	}
	if _, err := Kubectl(ctx, kc, "-n", ns, "wait", "--for=condition=Available", "deployment", "--all", "--timeout=600s"); err != nil {
		return err
	}
	sec := map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "metadata": map[string]any{"name": "pmm-secret"},
		"stringData": map[string]any{
			"PMM_ADMIN_PASSWORD":                     c.Get("password"),
			"PMM_CLICKHOUSE_USER":                    "clickhouse_pmm",
			"PMM_CLICKHOUSE_PASSWORD":                randomPassword(),
			"VMAGENT_remoteWrite_basicAuth_username": "victoriametrics_pmm",
			"VMAGENT_remoteWrite_basicAuth_password": randomPassword(),
			"PG_PASSWORD":                            randomPassword(),
			"GF_PASSWORD":                            randomPassword(),
		}}
	// Keep the secret of an earlier run: the databases already use it.
	if _, err := Kubectl(ctx, kc, "-n", ns, "get", "secret", "pmm-secret"); err != nil {
		if err := applyObjects(ctx, kc, ns, []map[string]any{sec}); err != nil {
			return err
		}
	}
	args := []string{"upgrade", "--install", "pmm-ha", "pmm-ha", "--repo", perconaCharts, "--version", ver,
		"-n", ns, "--set", "replicas=" + replicas, "--timeout", "10m"}
	if c.Get("size") == "small" {
		b, _ := json.Marshal(pmmHASmall)
		f := filepath.Join(DataDir(), "k8s", "pmm-ha-small.json")
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(f, b, 0o644); err != nil {
			return err
		}
		args = append(args, "-f", f)
	}
	if v := c.Get("values"); v != "" {
		args = append(args, "-f", v)
	}
	if _, err := run(ctx, env, "helm", args...); err != nil {
		return err
	}
	if err := waitUntil(ctx, 30*time.Minute, 5*time.Second, func(ctx context.Context) (bool, string, error) {
		out, err := Kubectl(ctx, kc, "-n", ns, "get", "sts", "pmm-ha", "-o", "jsonpath={.status.readyReplicas}")
		if err != nil {
			return false, "", err
		}
		got := strings.TrimSpace(out)
		return got == replicas, fmt.Sprintf("sts/pmm-ha in %s: %q of %s replicas ready", ns, got, replicas), nil
	}); err != nil {
		return err
	}
	if _, err := Kubectl(ctx, kc, "-n", ns, "wait", "--for=condition=Available", "deployment/pmm-ha-haproxy", "--timeout=300s"); err != nil {
		return err
	}
	return portForwardPMMHA(kc, ns)
}

// portForwardPMMHA forwards host port 8443 to the HAProxy service in the
// background, as anydbver does, so the UI answers on https://<host>:8443.
// It ends with the cluster.
func portForwardPMMHA(kc, ns string) error {
	log := filepath.Join(DataDir(), "k8s", "pmm-ha-port-forward.log")
	f, err := os.Create(log)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(Bin("kubectl"), "-n", ns, "port-forward", "svc/pmm-ha-haproxy", "8443:443", "--address", "0.0.0.0")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// destroy ends it: see stopPortForward.
	_ = os.WriteFile(kc+".port-forward.pid", []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	return cmd.Process.Release()
}

// stopPortForward ends the port-forward started for a cluster, if the
// recorded process is still that kubectl.
func stopPortForward(kc string) {
	pidFile := kc + ".port-forward.pid"
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	_ = os.Remove(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || !strings.Contains(string(cmdline), "port-forward") {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
}

// PMMHAReady proves the admin logs in through the HAProxy service, with
// every PMM replica ready.
func PMMHAReady(ctx context.Context, kc string, c *plan.Component) error {
	ns := PMMHANamespace(c)
	out, err := Kubectl(ctx, kc, "-n", ns, "get", "sts", "pmm-ha", "-o", "jsonpath={.status.readyReplicas}/{.spec.replicas}")
	if err != nil {
		return err
	}
	a, b, _ := strings.Cut(strings.TrimSpace(out), "/")
	if a == "" || a != b {
		return fmt.Errorf("sts/pmm-ha in %s: %s replicas ready", ns, strings.TrimSpace(out))
	}
	pass := strings.ReplaceAll(c.Get("password"), "'", "")
	return waitUntil(ctx, 2*time.Minute, 3*time.Second, func(ctx context.Context) (bool, string, error) {
		_, err := Kubectl(ctx, kc, "-n", ns, "exec", "pmm-ha-0", "-c", "pmm-ha", "--", "sh", "-c",
			"curl -skf -u 'admin:"+pass+"' https://pmm-ha-haproxy/v1/server/readyz >/dev/null && "+
				"curl -skf -u 'admin:"+pass+"' https://pmm-ha-haproxy/v1/users/me >/dev/null")
		return err == nil, "", err
	})
}

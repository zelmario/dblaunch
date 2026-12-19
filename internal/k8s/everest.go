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
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
)

// Percona Everest, as anydbver's `everest` command deploys it: a k3d
// cluster for the namespace, the everest chart from Percona's Helm
// repository as release everest-core in everest-system, and the UI
// forwarded to host port 8080.

// EverestNamespace is where the everest chart installs Everest.
const EverestNamespace = "everest-system"

// EverestNode is the plan node an Everest cluster belongs to, so destroy,
// verify and the kubeconfig path treat it as any other k3d node.
const EverestNode = "node0"

// EverestOptions are the everest command's flags.
type EverestOptions struct {
	Nodes   int    // k3d nodes, servers plus agents
	Version string // everest chart version; empty or latest for the newest
}

// InstallEverest creates the namespace's k3d cluster and installs
// Everest on it, then forwards the UI to host port 8080. It returns the
// kubeconfig path.
func InstallEverest(ctx context.Context, s docker.Scope, o EverestOptions) (string, error) {
	if err := EnsureTools(ctx); err != nil {
		return "", err
	}
	if err := CreateCluster(ctx, s, EverestNode, ClusterOptions{Nodes: o.Nodes}); err != nil {
		return "", err
	}
	kc := KubeconfigPath(ClusterName(s, EverestNode))
	args := []string{"upgrade", "--install", "everest-core", "everest", "--repo", perconaCharts,
		"--namespace", EverestNamespace, "--create-namespace", "--wait", "--timeout", "15m"}
	if o.Version != "" && o.Version != "latest" {
		args = append(args, "--version", o.Version)
	}
	if _, err := run(ctx, helmEnv(kc), "helm", args...); err != nil {
		return kc, err
	}
	if _, err := EverestReady(ctx, kc); err != nil {
		return kc, err
	}
	return kc, portForwardEverest(kc)
}

// portForwardEverest forwards host port 8080 to the everest service in the
// background, detached from the terminal. destroy ends it (stopPortForward).
func portForwardEverest(kc string) error {
	log := filepath.Join(DataDir(), "k8s", "everest-port-forward.log")
	f, err := os.Create(log)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(Bin("kubectl"), "-n", EverestNamespace, "port-forward", "svc/everest", "8080:8080", "--address", "0.0.0.0")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = os.WriteFile(kc+".port-forward.pid", []byte(fmt.Sprint(cmd.Process.Pid)), 0o600)
	return cmd.Process.Release()
}

// EverestPassword reads the admin's initial password from the
// everest-accounts secret. Everest stores it in clear until the admin
// changes it, then as a bcrypt hash, which is returned as "".
func EverestPassword(ctx context.Context, kc string) (string, error) {
	out, err := Kubectl(ctx, kc, "-n", EverestNamespace, "get", "secret", "everest-accounts", "-o", `jsonpath={.data.users\.yaml}`)
	if err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		return "", fmt.Errorf("everest-accounts: %w", err)
	}
	inAdmin := false
	for _, line := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(line, " ") && t != "" {
			inAdmin = strings.HasPrefix(t, "admin:")
			continue
		}
		if inAdmin && strings.HasPrefix(t, "passwordHash:") {
			pw := strings.Trim(strings.TrimSpace(strings.TrimPrefix(t, "passwordHash:")), `"'`)
			if strings.HasPrefix(pw, "$2") {
				return "", nil // changed by the admin: a bcrypt hash
			}
			return pw, nil
		}
	}
	return "", fmt.Errorf("everest-accounts has no admin password")
}

// withEverest runs f against the Everest API through a temporary
// port-forward on a free local port. It does not depend on the host's
// 8080 forward, which a user may have stopped.
func withEverest(ctx context.Context, kc string, f func(base string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, Bin("kubectl"), "-n", EverestNamespace, "port-forward", "svc/everest", ":8080", "--address", "127.0.0.1")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	// "Forwarding from 127.0.0.1:41234 -> 8080"
	port := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			line := sc.Text()
			if i := strings.Index(line, "127.0.0.1:"); i >= 0 && strings.HasPrefix(line, "Forwarding") {
				p, _, _ := strings.Cut(line[i+len("127.0.0.1:"):], " ")
				port <- p
				break
			}
		}
		_, _ = io.Copy(io.Discard, out)
	}()
	select {
	case p := <-port:
		return f("http://127.0.0.1:" + p)
	case <-time.After(20 * time.Second):
		return fmt.Errorf("kubectl port-forward to svc/everest did not start")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func everestCall(ctx context.Context, method, url, token, body string, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("%s %s: %s: %s", method, url, resp.Status, strings.TrimSpace(string(b)))
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, url, err)
		}
	}
	return resp.StatusCode, nil
}

// EverestCheck proves the Everest API serves requests: the admin logs in
// with the initial password and reads the server version, which it
// returns. When the admin changed the password, which cannot be read
// back, a rejected wrong login proves the API answers.
func EverestCheck(ctx context.Context, kc string) (string, error) {
	pw, err := EverestPassword(ctx, kc)
	if err != nil {
		return "", err
	}
	var version string
	err = withEverest(ctx, kc, func(base string) error {
		if pw == "" {
			code, err := everestCall(ctx, http.MethodPost, base+"/v1/session", "", `{"username":"admin","password":"-"}`, nil)
			if code == http.StatusUnauthorized {
				version = "unknown (admin password changed)"
				return nil
			}
			return err
		}
		body, _ := json.Marshal(map[string]string{"username": "admin", "password": pw})
		var tok struct {
			Token string `json:"token"`
		}
		if _, err := everestCall(ctx, http.MethodPost, base+"/v1/session", "", string(body), &tok); err != nil {
			return fmt.Errorf("admin login: %w", err)
		}
		var v struct {
			Version string `json:"version"`
		}
		if _, err := everestCall(ctx, http.MethodGet, base+"/v1/version", tok.Token, "", &v); err != nil {
			return err
		}
		version = v.Version
		return nil
	})
	return version, err
}

// EverestReady waits up to 5 minutes for the Everest API to pass
// EverestCheck, and returns the server version.
func EverestReady(ctx context.Context, kc string) (string, error) {
	if _, err := Kubectl(ctx, kc, "-n", EverestNamespace, "wait", "--for=condition=Available", "deployment", "--all", "--timeout=300s"); err != nil {
		return "", err
	}
	var version string
	err := waitUntil(ctx, 5*time.Minute, 2*time.Second, func(ctx context.Context) (bool, string, error) {
		v, err := EverestCheck(ctx, kc)
		if err != nil {
			return false, err.Error(), nil
		}
		version = v
		return true, "", nil
	})
	return version, err
}

// Package node creates node containers and runs commands in them.
package node

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
)

// Spec describes one node container.
type Spec struct {
	Scope    docker.Scope
	Name     string // node0
	Image    string
	Provider string
	OS       string
	Memory   string
	CPUs     string
	// Systemd runs the image's init as PID 1 with what systemd needs.
	Systemd bool
	// Unprivileged drops --privileged from a systemd node (anydbver's
	// --privileged=false). systemd still boots, with a private, writable
	// cgroup (Docker 25 or later).
	Unprivileged bool
	Env          []string
	Args         []string // extra docker run arguments, before the image
	Cmd          []string
}

// EnsureNetwork creates the namespace network when it does not exist.
func EnsureNetwork(ctx context.Context, s docker.Scope) error {
	out, err := docker.Run(ctx, "network", "ls", "-q", "--filter", "name=^"+s.Network()+"$")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return nil
	}
	_, err = docker.Run(ctx, "network", "create", "--label", docker.LabelUser+"="+s.User,
		"--label", docker.LabelNamespace+"="+s.Namespace, s.Network())
	if err != nil && strings.Contains(err.Error(), "already exists") {
		return nil
	}
	return err
}

// Create starts a node container.
func Create(ctx context.Context, sp Spec) error {
	name := sp.Scope.Container(sp.Name)
	args := []string{"run", "-d", "--name", name, "--hostname", sp.Name,
		"--network", sp.Scope.Network(), "--network-alias", sp.Name}
	labels := sp.Scope.Labels(sp.Name, sp.Provider, sp.OS)
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	if sp.Systemd {
		if sp.Unprivileged {
			args = append(args, "--security-opt", "writable-cgroups=true")
		} else {
			args = append(args, "--privileged")
		}
		args = append(args, "--cgroupns=private",
			"--tmpfs", "/run", "--tmpfs", "/run/lock", "--tmpfs", "/tmp:exec,mode=1777")
	}
	if sp.Memory != "" {
		args = append(args, "--memory", sp.Memory)
	}
	if sp.CPUs != "" {
		args = append(args, "--cpus", sp.CPUs)
	}
	for _, e := range sp.Env {
		args = append(args, "-e", e)
	}
	args = append(args, sp.Args...)
	args = append(args, sp.Image)
	args = append(args, sp.Cmd...)
	_, err := docker.Run(ctx, args...)
	return err
}

// Exec runs a bash script in a container and returns its output. On
// failure the error carries the last lines of output.
func Exec(ctx context.Context, container, script string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", "-u", "0", container, "bash", "-eo", "pipefail", "-s")
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		t := tail(out.String(), 25)
		if t == "" {
			return out.String(), err
		}
		return out.String(), fmt.Errorf("%s (%w)", t, err)
	}
	return out.String(), nil
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// WaitBoot waits until systemd reports the system running (or degraded,
// which still means every wanted unit was started).
func WaitBoot(ctx context.Context, container string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	script := `for i in $(seq 1 1200); do
  s=$(systemctl is-system-running 2>/dev/null || true)
  case "$s" in running|degraded) echo "$s"; exit 0;; esac
  sleep 0.05
done
echo "state: $s"; exit 1`
	for {
		out, err := Exec(ctx, container, script)
		if err == nil {
			return nil
		}
		// docker exec can fail for a moment while the container starts,
		// but a container that stopped will not come back.
		if st, _ := docker.Run(ctx, "inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", container); strings.HasPrefix(st, "exited") || strings.HasPrefix(st, "dead") {
			logs, _ := docker.Run(context.Background(), "logs", "--tail", "5", container)
			return fmt.Errorf("the container stopped while systemd booted (%s): %s", strings.TrimSpace(st), strings.TrimSpace(logs))
		}
		if ctx.Err() != nil {
			return fmt.Errorf("systemd did not finish booting: %s", strings.TrimSpace(out))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

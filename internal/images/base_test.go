package images

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestBaseDockerfiles(t *testing.T) {
	for _, n := range OSNames() {
		o, _ := LookupOS(n)
		df := BaseDockerfile(o)
		if !strings.Contains(df, "FROM "+o.From) || !(strings.Contains(df, "/sbin/init") || o.SystemdReplacement && strings.Contains(df, "systemctl init")) {
			t.Errorf("%s: bad Dockerfile:\n%s", n, df)
		}
	}
}

// TestBuildBoot builds base images and boots them with systemd. It needs
// Docker: set DBLAUNCH_DOCKER_TESTS=el9,jammy (or "all").
func TestBuildBoot(t *testing.T) {
	want := os.Getenv("DBLAUNCH_DOCKER_TESTS")
	if want == "" {
		t.Skip("DBLAUNCH_DOCKER_TESTS not set")
	}
	names := strings.Split(want, ",")
	if want == "all" {
		names = OSNames()
	}
	for _, n := range names {
		o, ok := LookupOS(n)
		if !ok {
			t.Fatalf("unknown OS %s", n)
		}
		df := BaseDockerfile(o)
		tag := Tag("base", n, df)
		ctx := context.Background()
		start := time.Now()
		var log bytes.Buffer
		if err := Build(ctx, tag, df, &log); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		built := time.Since(start)
		name := "dblaunch-test-boot-" + n
		exec.Command("docker", "rm", "-f", name).Run()
		start = time.Now()
		out, err := exec.Command("docker", "run", "-d", "--name", name, "--privileged", "--cgroupns=host",
			"-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw", "--tmpfs", "/run", "--tmpfs", "/run/lock", "--tmpfs", "/tmp",
			tag).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: run: %v %s", n, err, out)
		}
		state := ""
		for i := 0; i < 120; i++ {
			o, _ := exec.Command("docker", "exec", name, "systemctl", "is-system-running").Output()
			state = strings.TrimSpace(string(o))
			if state == "running" || state == "degraded" {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		booted := time.Since(start)
		failed, _ := exec.Command("docker", "exec", name, "systemctl", "--failed", "--no-legend").Output()
		sshd, _ := exec.Command("docker", "exec", name, "bash", "-c", "systemctl is-active sshd || systemctl is-active ssh").Output()
		exec.Command("docker", "rm", "-f", name).Run()
		t.Logf("%s: build %v, boot %v, state %s, sshd %s, failed units: %s", n, built.Round(time.Millisecond),
			booted.Round(time.Millisecond), state, strings.TrimSpace(string(sshd)), strings.TrimSpace(string(failed)))
		if state != "running" {
			t.Errorf("%s: system state %q, failed units:\n%s", n, state, failed)
		}
	}
}

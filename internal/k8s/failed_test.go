package k8s

import (
	"strings"
	"testing"
)

func TestErrorLines(t *testing.T) {
	log := strings.Join([]string{
		`time="2026-12-30T17:00:00Z" level=info msg="Starting k3s agent"`,
		`I1230 17:00:01.000000      12 server.go:1] Version: v1.35.5`,
		`E1230 17:00:02.000000      12 manager.go:9] failed to create fsnotify watcher: too many open files`,
		`time="2026-12-30T17:00:03Z" level=fatal msg="kubelet exited: too many open files"`,
		`time="2026-12-30T17:00:04Z" level=fatal msg="kubelet exited: too many open files"`,
		`Error: something else`,
	}, "\n")
	got := errorLines(log, 8)
	if len(got) != 2 || !strings.Contains(got[0], "fsnotify") || !strings.Contains(got[1], "level=fatal") {
		t.Fatalf("errorLines = %q", got)
	}
	if got := errorLines(log, 1); len(got) != 1 || !strings.Contains(got[0], "level=fatal") {
		t.Fatalf("errorLines n=1 = %q", got)
	}
}

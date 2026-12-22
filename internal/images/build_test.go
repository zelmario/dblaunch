package images

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A build that prints nothing is stopped after the stall limit, and one
// that keeps printing is not.
func TestBuildOnceStall(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "docker")
	script := "#!/bin/sh\ncat >/dev/null\nif [ -n \"$TICK\" ]; then for i in 1 2 3 4 5 6; do echo \"#1 0.1 line $i\"; sleep 0.2; done; exit 0; fi\nsleep 30\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	start := time.Now()
	stalled, err := buildOnce(context.Background(), "t", "FROM scratch", nil, time.Second)
	if !stalled || err == nil {
		t.Fatalf("silent build: stalled=%v err=%v", stalled, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("silent build stopped after %s", d)
	}

	t.Setenv("TICK", "1")
	stalled, err = buildOnce(context.Background(), "t", "FROM scratch", nil, time.Second)
	if stalled || err != nil {
		t.Fatalf("printing build: stalled=%v err=%v", stalled, err)
	}
}

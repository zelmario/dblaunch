package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/zelmario/dblaunch/internal/engine"
)

func TestProgressHeartbeat(t *testing.T) {
	var b bytes.Buffer
	p := newProgress(&b, false)
	now := time.Now()
	p.Event(engine.Event{Time: now.Add(-75 * time.Second), Step: "image/node-el8", Status: engine.Running})
	p.Event(engine.Event{Time: now.Add(-3 * time.Second), Step: "node1/ps/configure", Status: engine.Running})
	p.mu.Lock()
	st := p.status(0)
	p.mu.Unlock()
	if !strings.Contains(st, "running: image/node-el8 1m15s, node1/ps/configure 3s") {
		t.Errorf("status = %q", st)
	}
	p.Event(engine.Event{Step: "image/node-el8", Status: engine.Succeeded, Duration: 75 * time.Second})
	p.Close()
	if !strings.Contains(b.String(), "image/node-el8") || !strings.Contains(b.String(), "ok (75.0s)") {
		t.Errorf("output = %q", b.String())
	}
	if p.tty {
		t.Error("a buffer is not a terminal")
	}
}

func TestProgressStatusFitsWidth(t *testing.T) {
	p := &progress{t0: time.Now(), running: map[string]time.Time{}}
	for _, s := range []string{"node0/psmdb/configure", "node1/psmdb/configure", "node2/psmdb/configure", "node3/psmdb/configure"} {
		p.running[s] = time.Now()
	}
	st := p.status(70)
	if n := len([]rune(st)); n > 70 || !strings.Contains(st, "more") {
		t.Errorf("status(70) = %q (%d runes)", st, n)
	}
}

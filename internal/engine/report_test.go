package engine

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A report held back by the once-a-second limit is still shown.
func TestReportKeepsLatest(t *testing.T) {
	var mu sync.Mutex
	var got []string
	g := NewGraph()
	g.Add(Step{ID: "s", Run: func(ctx context.Context) error {
		Report(ctx, "a")
		Report(ctx, "b")
		Report(ctx, "c")
		time.Sleep(1200 * time.Millisecond)
		return nil
	}})
	_, err := g.Run(context.Background(), 0, func(e Event) {
		if e.Status == Progress {
			mu.Lock()
			got = append(got, e.Detail)
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "a" || got[1] != "c" {
		t.Fatalf("got %q, want [a c]", got)
	}
}

package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGraphParallelAndOrder(t *testing.T) {
	g := NewGraph()
	var mu sync.Mutex
	var order []string
	rec := func(id string, d time.Duration) func(context.Context) error {
		return func(context.Context) error {
			time.Sleep(d)
			mu.Lock()
			order = append(order, id)
			mu.Unlock()
			return nil
		}
	}
	// Three 100 ms installs in parallel, then a join that needs two of them.
	g.Add(Step{ID: "node0/install", Run: rec("node0/install", 100*time.Millisecond)})
	g.Add(Step{ID: "node1/install", Run: rec("node1/install", 100*time.Millisecond)})
	g.Add(Step{ID: "node2/install", Run: rec("node2/install", 100*time.Millisecond)})
	g.Add(Step{ID: "node1/join", Deps: []string{"node0/install", "node1/install"}, Run: rec("node1/join", 0)})
	t0 := time.Now()
	res, err := g.Run(context.Background(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(t0); el > 250*time.Millisecond {
		t.Errorf("not parallel: %v", el)
	}
	// node2/install is not a dependency of the join, so it may finish after it.
	pos := map[string]int{}
	for i, id := range order {
		pos[id] = i
	}
	if pos["node1/join"] < pos["node0/install"] || pos["node1/join"] < pos["node1/install"] {
		t.Errorf("join ran before its dependencies: %v", order)
	}
	for _, r := range res {
		if r.Status != Succeeded {
			t.Errorf("%s: %s", r.Step, r.Status)
		}
	}
}

func TestGraphFailureSkipsDependents(t *testing.T) {
	g := NewGraph()
	var ran atomic.Int32
	g.Add(Step{ID: "a", Node: "node0", Run: func(context.Context) error { return errors.New("boom") }})
	g.Add(Step{ID: "b", Deps: []string{"a"}, Run: func(context.Context) error { ran.Add(1); return nil }})
	g.Add(Step{ID: "c", Deps: []string{"b"}, Run: func(context.Context) error { ran.Add(1); return nil }})
	g.Add(Step{ID: "d", Run: func(context.Context) error { ran.Add(1); return nil }})
	res, err := g.Run(context.Background(), 0, nil)
	var se *StepError
	if !errors.As(err, &se) || se.Step != "a" || se.Node != "node0" {
		t.Fatalf("err = %v", err)
	}
	want := map[string]Status{"a": Failed, "b": Skipped, "c": Skipped, "d": Succeeded}
	for _, r := range res {
		if r.Status != want[r.Step] {
			t.Errorf("%s: %s, want %s", r.Step, r.Status, want[r.Step])
		}
	}
	if ran.Load() != 1 {
		t.Errorf("ran %d independent steps, want 1", ran.Load())
	}
}

func TestGraphTimeout(t *testing.T) {
	g := NewGraph()
	g.Add(Step{ID: "wait", Timeout: 50 * time.Millisecond, Run: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	_, err := g.Run(context.Background(), 0, nil)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestGraphValidate(t *testing.T) {
	g := NewGraph()
	g.Add(Step{ID: "a", Deps: []string{"b"}, Run: func(context.Context) error { return nil }})
	g.Add(Step{ID: "b", Deps: []string{"a"}, Run: func(context.Context) error { return nil }})
	if err := g.Validate(); err == nil {
		t.Fatal("cycle not detected")
	}
	g2 := NewGraph()
	g2.Add(Step{ID: "a", Deps: []string{"x"}, Run: func(context.Context) error { return nil }})
	if err := g2.Validate(); err == nil {
		t.Fatal("unknown dependency not detected")
	}
}

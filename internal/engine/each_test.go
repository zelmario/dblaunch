package engine

import (
	"context"
	"errors"
	"testing"
)

func TestEachWrapsRun(t *testing.T) {
	g := NewGraph()
	g.Add(Step{ID: "a", Run: func(context.Context) error { return errors.New("boom") }})
	ran := false
	g.Add(Step{ID: "b", Deps: []string{"a"}, Run: func(context.Context) error { ran = true; return nil }})
	var ids []string
	g.Each(func(s *Step) {
		ids = append(ids, s.ID)
		run := s.Run
		s.Run = func(ctx context.Context) error { _ = run(ctx); return nil }
	})
	if len(ids) != 2 || ids[0] != "a" {
		t.Fatalf("order %v", ids)
	}
	if _, err := g.Run(context.Background(), 0, nil); err != nil || !ran {
		t.Fatalf("err %v ran %v", err, ran)
	}
}

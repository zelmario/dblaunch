// Package engine runs a deployment: it builds images, creates containers
// and configures nodes as a graph of steps. Independent steps run in
// parallel; a step starts as soon as every step it depends on succeeded.
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Step is one unit of work, for example "node1: install" or
// "node1: join replica set of node0".
type Step struct {
	ID      string
	Node    string
	Deps    []string
	Timeout time.Duration // zero means no limit beyond the context
	Run     func(ctx context.Context) error
}

// Status of a step.
type Status string

const (
	Pending   Status = "pending"
	Running   Status = "running"
	Succeeded Status = "succeeded"
	Failed    Status = "failed"
	Skipped   Status = "skipped" // a dependency failed
	// Progress is not a change of status: a running step says what it is
	// doing (a package download, a layer pull) in Detail.
	Progress Status = "progress"
)

// Event reports a step changing status. Events are the progress stream of
// a deploy, printed as text or as JSON lines.
type Event struct {
	Time     time.Time     `json:"time"`
	Step     string        `json:"step"`
	Node     string        `json:"node,omitempty"`
	Status   Status        `json:"status"`
	Duration time.Duration `json:"duration_ns,omitempty"`
	Error    string        `json:"error,omitempty"`
	Detail   string        `json:"detail,omitempty"`
}

type reporterKey struct{}

// Report tells what a running step is doing, for the progress display. It
// does nothing outside a step. Reports come at most once a second.
func Report(ctx context.Context, detail string) {
	if f, ok := ctx.Value(reporterKey{}).(func(string)); ok {
		f(detail)
	}
}

// Result of one step.
type Result struct {
	Step     string        `json:"step"`
	Node     string        `json:"node,omitempty"`
	Status   Status        `json:"status"`
	Duration time.Duration `json:"duration_ns"`
	Error    string        `json:"error,omitempty"`
}

// StepError names the step that failed.
type StepError struct {
	Step, Node string
	Err        error
}

func (e *StepError) Error() string {
	if e.Node != "" {
		return fmt.Sprintf("%s: %s: %v", e.Node, e.Step, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Step, e.Err)
}

func (e *StepError) Unwrap() error { return e.Err }

// Graph is a set of steps.
type Graph struct {
	steps map[string]*Step
	order []string
}

// NewGraph returns an empty graph.
func NewGraph() *Graph { return &Graph{steps: map[string]*Step{}} }

// Add adds a step. IDs must be unique.
func (g *Graph) Add(s Step) {
	if _, dup := g.steps[s.ID]; dup {
		panic("engine: duplicate step " + s.ID)
	}
	st := s
	g.steps[s.ID] = &st
	g.order = append(g.order, s.ID)
}

// Each calls fn on every step, in the order they were added, so a caller
// can change them (wrap Run) before the graph runs.
func (g *Graph) Each(fn func(*Step)) {
	for _, id := range g.order {
		fn(g.steps[id])
	}
}

// Has reports whether a step exists.
func (g *Graph) Has(id string) bool { _, ok := g.steps[id]; return ok }

// Validate checks that every dependency exists and there is no cycle.
func (g *Graph) Validate() error {
	for _, id := range g.order {
		for _, d := range g.steps[id].Deps {
			if _, ok := g.steps[d]; !ok {
				return fmt.Errorf("step %q depends on unknown step %q", id, d)
			}
		}
	}
	state := map[string]int{} // 0 new, 1 visiting, 2 done
	var visit func(string, []string) error
	visit = func(id string, path []string) error {
		switch state[id] {
		case 1:
			return fmt.Errorf("dependency cycle: %s", strings.Join(append(path, id), " -> "))
		case 2:
			return nil
		}
		state[id] = 1
		for _, d := range g.steps[id].Deps {
			if err := visit(d, append(path, id)); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	for _, id := range g.order {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

// Run executes the graph. Every step runs at most once, as soon as its
// dependencies succeeded, with at most parallel steps at a time (0 means
// no limit). When a step fails, the steps that depend on it are skipped
// and the others still run to completion. events may be nil.
func (g *Graph) Run(ctx context.Context, parallel int, events func(Event)) ([]Result, error) {
	if err := g.Validate(); err != nil {
		return nil, err
	}
	if events == nil {
		events = func(Event) {}
	}
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		status   = map[string]Status{}
		results  = map[string]Result{}
		firstErr error
		sem      chan struct{}
	)
	if parallel > 0 {
		sem = make(chan struct{}, parallel)
	}
	for _, id := range g.order {
		status[id] = Pending
	}
	var schedule func()
	finish := func(s *Step, st Status, d time.Duration, err error) {
		mu.Lock()
		status[s.ID] = st
		r := Result{Step: s.ID, Node: s.Node, Status: st, Duration: d}
		if err != nil {
			r.Error = err.Error()
			if firstErr == nil && st == Failed {
				firstErr = &StepError{Step: s.ID, Node: s.Node, Err: err}
			}
		}
		results[s.ID] = r
		mu.Unlock()
		events(Event{Time: time.Now(), Step: s.ID, Node: s.Node, Status: st, Duration: d, Error: r.Error})
	}
	start := func(s *Step) {
		defer wg.Done()
		if sem != nil {
			sem <- struct{}{}
			defer func() { <-sem }()
		}
		events(Event{Time: time.Now(), Step: s.ID, Node: s.Node, Status: Running})
		sctx := ctx
		var cancel context.CancelFunc
		if s.Timeout > 0 {
			sctx, cancel = context.WithTimeout(ctx, s.Timeout)
		}
		// Reports go out at most once a second. One that comes sooner is
		// held and sent when the second is over, so the display always
		// ends up on the latest one.
		var (
			rmu     sync.Mutex
			last    time.Time
			sent    string
			pending string
			timer   *time.Timer
			done    bool
		)
		emit := func(d string) {
			sent, last = d, time.Now()
			events(Event{Time: last, Step: s.ID, Node: s.Node, Status: Progress, Detail: d})
		}
		sctx = context.WithValue(sctx, reporterKey{}, func(d string) {
			rmu.Lock()
			defer rmu.Unlock()
			if done {
				return
			}
			if wait := time.Second - time.Since(last); wait > 0 {
				pending = d
				if timer == nil {
					timer = time.AfterFunc(wait, func() {
						rmu.Lock()
						defer rmu.Unlock()
						timer = nil
						if !done && pending != "" && pending != sent {
							emit(pending)
						}
						pending = ""
					})
				}
				return
			}
			pending = ""
			if d != sent {
				emit(d)
			}
		})
		t0 := time.Now()
		err := s.Run(sctx)
		// No report may follow the step's end.
		rmu.Lock()
		done = true
		if timer != nil {
			timer.Stop()
		}
		rmu.Unlock()
		if cancel != nil {
			if errors.Is(sctx.Err(), context.DeadlineExceeded) && err != nil {
				err = fmt.Errorf("timed out after %v: %w", s.Timeout, err)
			}
			cancel()
		}
		if err != nil {
			finish(s, Failed, time.Since(t0), err)
		} else {
			finish(s, Succeeded, time.Since(t0), nil)
		}
		schedule()
	}
	// schedule starts every pending step whose dependencies are done, and
	// skips the ones whose dependencies failed.
	schedule = func() {
		for {
			var ready []*Step
			var skip []*Step
			mu.Lock()
			for _, id := range g.order {
				if status[id] != Pending {
					continue
				}
				s := g.steps[id]
				ok, bad := true, false
				for _, d := range s.Deps {
					switch status[d] {
					case Succeeded:
					case Failed, Skipped:
						bad = true
					default:
						ok = false
					}
				}
				switch {
				case bad:
					status[id] = Skipped
					skip = append(skip, s)
				case ok:
					status[id] = Running
					ready = append(ready, s)
				}
			}
			mu.Unlock()
			for _, s := range skip {
				finish(s, Skipped, 0, errors.New("a dependency failed"))
			}
			for _, s := range ready {
				wg.Add(1)
				go start(s)
			}
			if len(skip) == 0 {
				return
			}
		}
	}
	schedule()
	wg.Wait()
	out := make([]Result, 0, len(results))
	for _, id := range g.order {
		out = append(out, results[id])
	}
	return out, firstErr
}

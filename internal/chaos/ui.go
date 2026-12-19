package chaos

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

//go:embed ui.html
var uiPage []byte

// UIOptions configure the web UI.
type UIOptions struct {
	Port int
	// TTL: with no request for this long (the page polls every 2 s), the
	// UI clears everything and exits.
	TTL time.Duration
	// Flux: draw link ranges again every Flux; 0 is off.
	Flux time.Duration
	// Out receives the banner.
	Out io.Writer
	// OpenBrowser tries to open the page.
	OpenBrowser bool
}

type ui struct {
	c      *Chaos
	mu     sync.Mutex
	last   time.Time
	flux   time.Duration
	fluxC  chan struct{}
	flaps  map[string]chan struct{}
	monkey chan struct{}
	every  time.Duration
}

// ServeUI runs the web UI until Ctrl-C or the inactivity TTL, then clears
// everything it set.
func (c *Chaos) ServeUI(ctx context.Context, o UIOptions) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	u := &ui{c: c, last: time.Now(), flaps: map[string]chan struct{}{}}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", o.Port))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(uiPage)
	})
	mux.HandleFunc("/api/topology", u.api(u.topology))
	mux.HandleFunc("/api/links", u.api(func(r *http.Request) (any, error) {
		st, err := c.Load()
		return st.Links, err
	}))
	mux.HandleFunc("/api/link", u.api(u.link))
	mux.HandleFunc("/api/node", u.api(u.nodeAction))
	mux.HandleFunc("/api/measure", u.api(func(r *http.Request) (any, error) {
		return c.Measure(r.Context(), r.URL.Query().Get("a"), r.URL.Query().Get("b"))
	}))
	mux.HandleFunc("/api/clear", u.api(func(r *http.Request) (any, error) {
		u.stopAll()
		return "cleared", c.Clear(r.Context())
	}))
	mux.HandleFunc("/api/flux", u.api(u.setFlux))
	mux.HandleFunc("/api/flap", u.api(u.flap))
	mux.HandleFunc("/api/monkey", u.api(u.setMonkey))
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	url := fmt.Sprintf("http://127.0.0.1:%d/", o.Port)
	if o.Out != nil {
		fmt.Fprintf(o.Out, "Chaos UI for namespace %s: %s\nCtrl-C clears every fault and exits.\n", c.Scope.Namespace, url)
	}
	if o.OpenBrowser {
		openBrowser(url)
	}
	if o.Flux > 0 {
		u.startFlux(o.Flux)
	}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-tick.C:
			u.mu.Lock()
			idle := time.Since(u.last)
			u.mu.Unlock()
			if o.TTL > 0 && idle > o.TTL {
				break loop
			}
		}
	}
	u.stopAll()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	cctx, cancel2 := context.WithTimeout(context.Background(), time.Minute)
	defer cancel2()
	return c.Clear(cctx)
}

func openBrowser(url string) {
	for _, b := range []string{"wslview", "explorer.exe", "xdg-open", "open"} {
		if p, err := exec.LookPath(b); err == nil {
			_ = exec.Command(p, url).Start()
			return
		}
	}
}

func (u *ui) api(f func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.last = time.Now()
		u.mu.Unlock()
		v, err := f(r)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}
}

func decode(r *http.Request, v any) error {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		return fmt.Errorf("use POST")
	}
	return json.NewDecoder(r.Body).Decode(v)
}

func (u *ui) topology(r *http.Request) (any, error) {
	nodes, err := u.c.Status(r.Context())
	if err != nil {
		return nil, err
	}
	st, err := u.c.Load()
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	var flaps []string
	for k := range u.flaps {
		flaps = append(flaps, k)
	}
	return map[string]any{"namespace": u.c.Scope.Namespace, "nodes": nodes, "links": st.Links,
		"flux": int(u.flux.Seconds()), "monkey": u.monkey != nil, "flaps": flaps}, nil
}

func (u *ui) link(r *http.Request) (any, error) {
	var req struct {
		A, B   string
		Params map[string]string
		Remove bool
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Remove || r.Method == http.MethodDelete {
		return "removed", u.c.RemoveLink(r.Context(), req.A, req.B)
	}
	var args []string
	for k, v := range req.Params {
		if v != "" {
			args = append(args, k+"="+v)
		}
	}
	p, err := ParseParams(args)
	if err != nil {
		return nil, err
	}
	return p, u.c.SetLink(r.Context(), req.A, req.B, p, 0)
}

func (u *ui) nodeAction(r *http.Request) (any, error) {
	var req struct{ Node, Action string }
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	return req.Action, u.c.Action(r.Context(), req.Action, req.Node)
}

func (u *ui) setFlux(r *http.Request) (any, error) {
	var req struct{ Seconds int }
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	u.startFlux(time.Duration(req.Seconds) * time.Second)
	return req.Seconds, nil
}

// startFlux redraws ranged link values every d; 0 stops it.
func (u *ui) startFlux(d time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.fluxC != nil {
		close(u.fluxC)
		u.fluxC = nil
	}
	u.flux = d
	if d <= 0 {
		return
	}
	done := make(chan struct{})
	u.fluxC = done
	go func() {
		t := time.NewTicker(d)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				_ = u.c.Reconcile(context.Background())
			}
		}
	}()
}

// flap takes the link between a and b down for Down seconds, then back
// to its settings for Up seconds, until stopped.
func (u *ui) flap(r *http.Request) (any, error) {
	var req struct {
		A, B     string
		Down, Up int
		Stop     bool
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	k := pairKey(req.A, req.B)
	u.mu.Lock()
	if ch, ok := u.flaps[k]; ok {
		close(ch)
		delete(u.flaps, k)
	}
	u.mu.Unlock()
	if req.Stop {
		return "stopped", nil
	}
	if req.Down <= 0 {
		req.Down = 5
	}
	if req.Up <= 0 {
		req.Up = 10
	}
	var orig Params
	if st, err := u.c.Load(); err == nil {
		for _, l := range st.Links {
			if pairKey(l.A, l.B) == k {
				orig = l.Params
			}
		}
	}
	done := make(chan struct{})
	u.mu.Lock()
	u.flaps[k] = done
	u.mu.Unlock()
	go func() {
		ctx := context.Background()
		restore := func() {
			if orig != nil {
				_ = u.c.SetLink(ctx, req.A, req.B, orig, 0)
			} else {
				_ = u.c.RemoveLink(ctx, req.A, req.B)
			}
		}
		for {
			_ = u.c.SetLink(ctx, req.A, req.B, Params{"loss": "100%"}, 0)
			select {
			case <-done:
				restore()
				return
			case <-time.After(time.Duration(req.Down) * time.Second):
			}
			restore()
			select {
			case <-done:
				return
			case <-time.After(time.Duration(req.Up) * time.Second):
			}
		}
	}()
	return "flapping", nil
}

// setMonkey pauses or kills a random running node every interval and
// recovers it after half of it. It never touches the last running node.
func (u *ui) setMonkey(r *http.Request) (any, error) {
	var req struct {
		On       bool
		Interval int
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	u.mu.Lock()
	if u.monkey != nil {
		close(u.monkey)
		u.monkey = nil
	}
	if !req.On {
		u.mu.Unlock()
		return "off", nil
	}
	if req.Interval <= 0 {
		req.Interval = 15
	}
	done := make(chan struct{})
	u.monkey = done
	u.mu.Unlock()
	every := time.Duration(req.Interval) * time.Second
	go func() {
		rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
		for {
			select {
			case <-done:
				return
			case <-time.After(every):
			}
			ctx := context.Background()
			nodes, err := u.c.Nodes(ctx)
			if err != nil {
				continue
			}
			var up []Node
			for _, n := range nodes {
				if n.State == "running" {
					up = append(up, n)
				}
			}
			if len(up) < 2 {
				continue
			}
			victim := up[rnd.Intn(len(up))]
			act, undo := "pause", "unpause"
			if rnd.Intn(2) == 0 {
				act, undo = "kill", "start"
			}
			if u.c.Action(ctx, act, victim.Name) != nil {
				continue
			}
			select {
			case <-done:
			case <-time.After(every / 2):
			}
			_ = u.c.Action(ctx, undo, victim.Name)
		}
	}()
	return "on", nil
}

func (u *ui) stopAll() {
	u.startFlux(0)
	u.mu.Lock()
	defer u.mu.Unlock()
	for k, ch := range u.flaps {
		close(ch)
		delete(u.flaps, k)
	}
	if u.monkey != nil {
		close(u.monkey)
		u.monkey = nil
	}
}

package cli

import (
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/zelmario/dblaunch/internal/engine"
)

// progress prints a deploy as it runs. Every finished step gets a line. A
// step can take minutes (a first image build downloads hundreds of MB), so
// the steps still running are shown too: on a terminal as a status line
// redrawn in place, elsewhere (CI, a pipe, an agent) as a line every
// heartbeat, so a long step never looks like a hang.
type progress struct {
	w         io.Writer
	tty       bool
	verbose   bool
	heartbeat time.Duration
	t0        time.Time

	mu      sync.Mutex
	running map[string]time.Time
	detail  map[string]string // what a running step last said it does
	done    int
	shown   bool // a status line is on screen
	frame   int
	stop    chan struct{}
	stopped chan struct{}
}

func newProgress(w io.Writer, verbose bool) *progress {
	p := &progress{w: w, verbose: verbose, heartbeat: 30 * time.Second, t0: time.Now(),
		running: map[string]time.Time{}, detail: map[string]string{}, stop: make(chan struct{}), stopped: make(chan struct{})}
	if f, ok := w.(*os.File); ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb" {
		p.tty = true
	}
	go p.loop()
	return p
}

// Event records one engine event and prints what it means.
func (p *progress) Event(e engine.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	el := time.Since(p.t0).Seconds()
	if e.Status != engine.Running && e.Status != engine.Progress {
		delete(p.detail, e.Step)
	}
	switch e.Status {
	case engine.Progress:
		if _, ok := p.running[e.Step]; ok {
			p.detail[e.Step] = e.Detail
		}
	case engine.Running:
		p.running[e.Step] = e.Time
		if p.verbose {
			p.line(fmt.Sprintf("%6.1fs  %-40s started", el, e.Step))
		}
	case engine.Succeeded:
		delete(p.running, e.Step)
		p.done++
		p.line(fmt.Sprintf("%6.1fs  %-40s ok (%.1fs)", el, e.Step, e.Duration.Seconds()))
	case engine.Failed:
		delete(p.running, e.Step)
		p.line(fmt.Sprintf("%6.1fs  %-40s FAILED (%.1fs)", el, e.Step, e.Duration.Seconds()))
	case engine.Skipped:
		delete(p.running, e.Step)
		if p.verbose {
			p.line(fmt.Sprintf("%6.1fs  %-40s skipped", el, e.Step))
		}
	}
	if p.tty {
		p.draw()
	}
}

// line prints a permanent line, above the status line on a terminal.
func (p *progress) line(s string) {
	if p.shown {
		fmt.Fprint(p.w, "\r\033[K")
		p.shown = false
	}
	fmt.Fprintln(p.w, s)
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// status describes the running steps, longest running first.
func (p *progress) status(width int) string {
	if len(p.running) == 0 {
		return ""
	}
	type r struct {
		step string
		d    time.Duration
	}
	var rs []r
	now := time.Now()
	for s, t := range p.running {
		rs = append(rs, r{s, now.Sub(t)})
	}
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].d != rs[j].d {
			return rs[i].d > rs[j].d
		}
		return rs[i].step < rs[j].step
	})
	var parts []string
	for _, x := range rs {
		part := fmt.Sprintf("%s %s", x.step, fmtDur(x.d))
		if d := p.detail[x.step]; d != "" {
			part += " (" + d + ")"
		}
		parts = append(parts, part)
	}
	head := fmt.Sprintf("%6.1fs  %d done, running: ", time.Since(p.t0).Seconds(), p.done)
	out := head
	for i, part := range parts {
		sep := ""
		if i > 0 {
			sep = ", "
		}
		if width > 0 && runeLen(out+sep+part) > width-10 {
			more := fmt.Sprintf(" +%d more", len(parts)-i)
			if i == 0 {
				return out + truncate(part, width-runeLen(out)-len(more)) + more
			}
			return out + more
		}
		out += sep + part
	}
	return out
}

func runeLen(s string) int { return len([]rune(s)) }

func truncate(s string, n int) string {
	r := []rune(s)
	switch {
	case n < 2:
		return ""
	case len(r) <= n:
		return s
	}
	return string(r[:n-1]) + "…"
}

func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

func (p *progress) draw() {
	width := 0
	if f, ok := p.w.(*os.File); ok {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil {
			width = w - 3
		}
	}
	st := p.status(width)
	if st == "" {
		if p.shown {
			fmt.Fprint(p.w, "\r\033[K")
			p.shown = false
		}
		return
	}
	p.frame++
	fmt.Fprintf(p.w, "\r\033[K%s %s", spinner[p.frame%len(spinner)], st)
	p.shown = true
}

func (p *progress) loop() {
	defer close(p.stopped)
	tick := 150 * time.Millisecond
	if !p.tty {
		tick = p.heartbeat
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.mu.Lock()
			if p.tty {
				p.draw()
			} else if st := p.status(0); st != "" {
				fmt.Fprintln(p.w, st)
			}
			p.mu.Unlock()
		}
	}
}

// Close stops the status line and clears it.
func (p *progress) Close() {
	close(p.stop)
	<-p.stopped
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.shown {
		fmt.Fprint(p.w, "\r\033[K")
		p.shown = false
	}
}

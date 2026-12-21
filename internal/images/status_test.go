package images

import (
	"context"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/engine"
)

func TestBuildReporter(t *testing.T) {
	var got []string
	g := engine.NewGraph()
	g.Add(engine.Step{ID: "image", Run: func(ctx context.Context) error {
		w := &lineWriter{fn: buildReporter(ctx)}
		w.Write([]byte("#5 [2/3] RUN dnf -y install x\n#5 1.20 (3/9): percona-server-8.0.rpm   41 MB/s | 80 MB  00:01\r"))
		return nil
	}})
	_, err := g.Run(context.Background(), 0, func(e engine.Event) {
		if e.Status == engine.Progress {
			got = append(got, e.Detail)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	// Reports come at most once a second: the first one is kept.
	if len(got) != 1 || got[0] != "building the image, step 2/3: installing packages with dnf" {
		t.Fatalf("got %q", got)
	}
	// Outside a step there is no reporter: nothing happens, nothing panics.
	buildReporter(context.Background())("#5 [2/3] RUN dnf -y install x")
	if m := bkLine.FindStringSubmatch("#5 1.20 (3/9): a   41 MB/s"); m == nil || strings.Join(strings.Fields(m[1]), " ") != "(3/9): a 41 MB/s" {
		t.Fatalf("bkLine: %q", m)
	}
}

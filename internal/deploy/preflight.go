package deploy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zelmario/dblaunch/internal/docker"
	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/k8s"
	"github.com/zelmario/dblaunch/internal/plan"
	"github.com/zelmario/dblaunch/internal/recipes"
)

// NodeImage returns the vendor image an image node runs, or "".
func NodeImage(n *plan.Node, defaultTag func(string) string) string {
	if n.Provider != plan.ProviderImage {
		return ""
	}
	comp, fr, ok := recipes.MainFast(n)
	if !ok {
		return ""
	}
	def := ""
	if defaultTag != nil {
		def = defaultTag(comp.Keyword)
	}
	return recipes.ImageRef(fr, comp, def)
}

// Preflight checks what the catalogue cannot: that the vendor images of
// image nodes and the operator versions asked for exist. A deploy runs it
// before it removes the namespace, so a typo in a version does not cost
// the environment. A registry or GitHub that cannot be reached is not an
// error: the deploy finds out soon enough.
func Preflight(ctx context.Context, p *plan.Plan, defaultTag func(string) string) error {
	type item struct{ what, ref string }
	var items []item
	for _, n := range p.Nodes {
		if ref := NodeImage(n, defaultTag); ref != "" {
			items = append(items, item{"image", ref})
		}
		for _, c := range n.Components {
			op, ok := k8s.Operators[c.Keyword]
			v := strings.TrimPrefix(c.Spec, "v")
			if !ok || v == "" || v == "latest" {
				continue
			}
			items = append(items, item{c.Keyword, op.Repo + "@v" + v})
		}
	}
	errs := make([]string, len(items))
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func(i int, it item) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if it.what == "image" {
				if images.Exists(cctx, it.ref) {
					return
				}
				out, err := docker.Run(cctx, "manifest", "inspect", it.ref)
				if err != nil && missingManifest(out+" "+err.Error()) {
					errs[i] = fmt.Sprintf("image %s does not exist in its registry", it.ref)
				}
				return
			}
			repo, ver, _ := strings.Cut(it.ref, "@")
			req, _ := http.NewRequestWithContext(cctx, http.MethodHead, "https://github.com/"+repo+"/tree/"+ver, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound {
				errs[i] = fmt.Sprintf("%s %s does not exist: %s has no tag %s", it.what, strings.TrimPrefix(ver, "v"), repo, ver)
			}
		}(i, it)
	}
	wg.Wait()
	bad := windowsPreflight(ctx, p)
	for _, e := range errs {
		if e != "" {
			bad = append(bad, e)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s", strings.Join(bad, "; "))
	}
	return nil
}

func missingManifest(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "no such manifest") || strings.Contains(s, "manifest unknown") ||
		strings.Contains(s, "not found") || strings.Contains(s, "does not exist")
}

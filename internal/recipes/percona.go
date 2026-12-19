package recipes

import (
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// perconaDeps returns the Percona repositories that packages from repo
// depend on. Recent Percona servers require percona-telemetry-agent, which
// is published in the separate "telemetry" repository. It is installed
// with telemetry disabled.
func perconaDeps(repo catalog.Repo, more ...string) []catalog.Repo {
	const host = "https://repo.percona.com/"
	if !strings.HasPrefix(repo.BaseURL, host) {
		return nil
	}
	rest := strings.TrimPrefix(repo.BaseURL, host)
	_, path, ok := strings.Cut(rest, "/")
	if !ok {
		return nil
	}
	var out []catalog.Repo
	for _, name := range append([]string{"telemetry"}, more...) {
		t := repo
		t.Name = name + "-release"
		t.BaseURL = host + name + "/" + path
		t.Module = ""
		if repo.Kind == "deb" {
			t.BaseURL = host + name + "/apt"
		}
		out = append(out, t)
	}
	return out
}

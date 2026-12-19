package recipes

import (
	"strings"

	"github.com/zelmario/dblaunch/internal/catalog"
)

// perconaDeps returns the Percona repositories that packages from repo
// depend on. Recent Percona servers require percona-telemetry-agent, which
// is published in the separate "telemetry" repository. It is installed
// with telemetry disabled.
func perconaDeps(repo catalog.Repo) []catalog.Repo {
	const host = "https://repo.percona.com/"
	if !strings.HasPrefix(repo.BaseURL, host) {
		return nil
	}
	rest := strings.TrimPrefix(repo.BaseURL, host)
	_, path, ok := strings.Cut(rest, "/")
	if !ok {
		return nil
	}
	t := repo
	t.Name = "telemetry-release"
	t.BaseURL = host + "telemetry/" + path
	t.Module = ""
	return []catalog.Repo{t}
}

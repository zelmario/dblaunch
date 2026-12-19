package images

import (
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/catalog"
)

func TestProductDockerfileOneEntryPerRepository(t *testing.T) {
	o, _ := LookupOS("jammy")
	key := "https://repo.percona.com/yum/PERCONA-PACKAGING-KEY"
	release := catalog.Repo{Kind: "deb", Name: "ppg-17-release", BaseURL: "https://repo.percona.com/ppg-17/apt", Suite: "jammy", Comps: "main", GPGKey: key}
	tools := release
	tools.Name, tools.BaseURL = "ppg-17-tools", release.BaseURL+"/"
	df := ProductDockerfile(o, "base", []Install{{Repo: release, Packages: []string{"percona-postgresql-17"}}, {Repo: tools, Packages: []string{"percona-patroni"}}})
	if n := strings.Count(df, "repo.percona.com/ppg-17/apt"); n != 1 {
		t.Errorf("ppg-17 is listed %d times:\n%s", n, df)
	}
	if !strings.Contains(df, "percona-patroni") || !strings.Contains(df, "percona-postgresql-17") {
		t.Errorf("a package is missing:\n%s", df)
	}
}

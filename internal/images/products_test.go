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

func TestProductDockerfileStages(t *testing.T) {
	in := Install{Packages: []string{"libaio"}, Post: []string{"echo ok"},
		Stages: []Stage{{Tag: "dblaunch/alisql:8.0.44-3-x86_64-abc", Paths: []string{"/opt/alisql"}}}}
	df := ProductDockerfile(OS{Name: "el8", Family: FamilyEL}, "base", []Install{in})
	cp := strings.Index(df, "COPY --from=dblaunch/alisql:8.0.44-3-x86_64-abc /opt/alisql /opt/alisql\n")
	run := strings.Index(df, "RUN echo ok")
	if cp < 0 || run < cp {
		t.Errorf("stage paths must be copied before the post commands:\n%s", df)
	}
}

package recipes

import (
	"testing"

	"github.com/zelmario/dblaunch/internal/catalog"
)

func TestPerconaRepoOverride(t *testing.T) {
	el := catalog.Repo{Kind: "rpm", Name: "pdpxc-97-lts-release", BaseURL: "https://repo.percona.com/pdpxc-97-lts/yum/release/8/RPMS/x86_64/"}
	r, err := perconaRepoOverride(el, "ppg-17")
	if err != nil || r.Name != "ppg-17-release" || r.BaseURL != "https://repo.percona.com/ppg-17/yum/release/8/RPMS/x86_64/" {
		t.Errorf("rpm: %+v %v", r, err)
	}
	deb := catalog.Repo{Kind: "deb", Name: "pdpxc-84-lts-release", BaseURL: "https://repo.percona.com/pdpxc-84-lts/apt", Suite: "jammy"}
	r, err = perconaRepoOverride(deb, "ppg-17")
	if err != nil || r.BaseURL != "https://repo.percona.com/ppg-17/apt" || r.Suite != "jammy" {
		t.Errorf("deb: %+v %v", r, err)
	}
	if r, _ := perconaRepoOverride(el, ""); r != el {
		t.Errorf("no repo= changed the repository: %+v", r)
	}
	if _, err := perconaRepoOverride(el, "x/../y"); err == nil {
		t.Error("a path was accepted as a repository name")
	}
	if _, err := perconaRepoOverride(catalog.Repo{Name: "haproxy", BaseURL: "https://example.com/haproxy/"}, "ppg-17"); err == nil {
		t.Error("a non-Percona repository was rewritten")
	}
}

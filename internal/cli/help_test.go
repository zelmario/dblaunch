package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zelmario/dblaunch/internal/corpus"
	"github.com/zelmario/dblaunch/internal/plan"
)

// Every example deploy help prints must pass validation, with the
// built-in catalogue, as the user would run it.
func TestHelpExamplesValidate(t *testing.T) {
	cat, err := loadCatalog()
	if err != nil {
		t.Skip("no catalogue:", err)
	}
	ex := corpus.Examples()
	if len(ex) < 100 {
		t.Fatalf("only %d examples", len(ex))
	}
	for _, e := range ex {
		if _, errs := plan.Build(e.Args, plan.Options{Namespace: "t", Catalog: cat}); errs != nil {
			t.Errorf("%s: %v", e.Name, errs)
		}
	}
}

func TestHelpTopics(t *testing.T) {
	for args, want := range map[string]string{
		"deploy help":            "dblaunch deploy help keywords",
		"deploy help pbm":        "examples:",
		"help pbm":               "percona-backup-mongodb (aliases: pbm)",
		"help keywords":          "percona-server-mongodb",
		"help deploy":            "Usage:",
		"deploy help pbm valkey": "valkey",
	} {
		var out, errb bytes.Buffer
		if code := Main(strings.Fields(args), &out, &errb); code != 0 {
			t.Errorf("%s: exit %d: %s", args, code, errb.String())
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%s: no %q in output", args, want)
		}
	}
}

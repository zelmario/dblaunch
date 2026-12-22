package k8s

import (
	"reflect"
	"testing"
)

func TestOpenPulls(t *testing.T) {
	ev := func(reason, pod, msg, ts string) k8sEvent {
		e := k8sEvent{Reason: reason, Message: msg, LastTimestamp: ts}
		e.InvolvedObject.Name = pod
		return e
	}
	got := openPulls([]k8sEvent{
		ev("Pulling", "pg-0", `Pulling image "docker.io/percona/percona-distribution-postgresql:17.9-1"`, "2026-12-22T15:00:01Z"),
		ev("Pulling", "repo-0", `Pulling image "docker.io/percona/percona-pgbackrest:2.58.0-1"`, "2026-12-22T15:00:02Z"),
		ev("Pulled", "repo-0", `Successfully pulled image "docker.io/percona/percona-pgbackrest:2.58.0-1" in 4m44s`, "2026-12-22T15:04:46Z"),
		ev("Pulling", "pg-1", `Pulling image "docker.io/percona/percona-distribution-postgresql:17.9-1"`, "2026-12-22T15:00:03Z"),
	})
	want := []string{"percona-distribution-postgresql:17.9-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

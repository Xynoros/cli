package launcher

import (
	"slices"
	"testing"
)

// Every worker is given its seconds to say how each job it holds has ended.
func TestAnyWorkerIsGivenTimeToStop(t *testing.T) {
	for _, name := range []string{workerContainer(localWorker), workerContainer("cloud")} {
		if got, want := stopCommand(name, "handle"), []string{"stop", "-t", "30", "handle"}; !slices.Equal(got, want) {
			t.Errorf("%s is stopped by %q, want %q", name, got, want)
		}
	}
	if got, want := stopCommand(sharedContainer("identity"), "handle"), []string{"stop", "handle"}; !slices.Equal(got, want) {
		t.Errorf("the issuer is stopped by %q, want %q", got, want)
	}
}

// A worker's container has the worker's name in it: one without a name is no
// role's here.
func TestOnlyANamedWorkersContainerIsAWorkers(t *testing.T) {
	for name, want := range map[string]string{"xynolog-worker-" + localWorker: "worker", "xynolog-worker-cloud": "worker", "xynolog-worker": ""} {
		if got := sharedRoleOf(name); got != want {
			t.Errorf("the role of %s is %q, want %q", name, got, want)
		}
	}
}

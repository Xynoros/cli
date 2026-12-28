package launcher

import (
	"slices"
	"testing"
)

// Every worker is given its seconds to say how each job it holds has ended,
// the one an older launcher ran, which has no name, too.
func TestAnyWorkerIsGivenTimeToStop(t *testing.T) {
	for _, name := range []string{workerContainer(localWorker), workerContainer("cloud"), workerContainer("")} {
		if got, want := stopCommand(name, "handle"), []string{"stop", "-t", workerStopSeconds, "handle"}; !slices.Equal(got, want) {
			t.Errorf("%s is stopped by %q, want %q", name, got, want)
		}
	}
	if got, want := stopCommand(sharedContainer("identity"), "handle"), []string{"stop", "handle"}; !slices.Equal(got, want) {
		t.Errorf("the issuer is stopped by %q, want %q", got, want)
	}
}

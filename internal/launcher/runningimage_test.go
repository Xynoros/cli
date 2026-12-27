package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xynolog/cli/internal/launcher/harness"
)

// A shared container is kept when it runs the very image a start would run,
// in whatever form the runtime reports it, and restarted when it runs another.
// The runtimes are the fake the launcher's scenarios run.
func TestContainerCurrentKnowsTheImageInEveryRuntimesForm(t *testing.T) {
	dir := t.TempDir()
	for _, rt := range []string{"container", "docker", "podman"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, harness.Exe(rt)), "./fakert").CombinedOutput(); err != nil {
			t.Fatalf("building fakert as %s: %v\n%s", rt, err, out)
		}
	}
	t.Setenv("PATH", dir)

	pinned := "@sha256:" + strings.Repeat("3d", 32)
	other := "@sha256:" + strings.Repeat("0f", 32)
	for _, c := range []struct {
		name, running, desired string
		marker                 string // a marker file that lists desired
		current                bool
	}{
		{name: "a Hub library image, pinned", running: "postgres:15.18-alpine" + pinned, desired: "postgres:15.18-alpine" + pinned, current: true},
		{name: "a Hub image, pinned", running: "prom/prometheus:v3.9.1" + pinned, desired: "prom/prometheus:v3.9.1" + pinned, current: true},
		{name: "another registry's image, pinned", running: "quay.io/keycloak/keycloak:26.7.4" + pinned, desired: "quay.io/keycloak/keycloak:26.7.4" + pinned, current: true},
		{name: "another tag of the pinned digest", running: "ghcr.io/xynolog/xynolog-worker:26.12.1" + pinned, desired: "ghcr.io/xynolog/xynolog-worker:latest" + pinned, current: true},
		{name: "another digest under the same tag", running: "postgres:15.18-alpine" + other, desired: "postgres:15.18-alpine" + pinned},
		{name: "a tag, where a digest is wanted", running: "postgres:15.18-alpine", desired: "postgres:15.18-alpine" + pinned},
		{name: "a Hub image by its tag", running: "qdrant/qdrant:v1.19.1", desired: "qdrant/qdrant:v1.19.1", current: true},
		{name: "a Hub image by its tag, the registry written out", running: "qdrant/qdrant:v1.19.1", desired: "docker.io/qdrant/qdrant:v1.19.1", current: true},
		{name: "a Hub library image with no tag", running: "postgres", desired: "postgres", current: true},
		{name: "another tag", running: "qdrant/qdrant:v1.19.0", desired: "qdrant/qdrant:v1.19.1"},
		{name: "another image of the same tag", running: "example/qdrant:v1.19.1", desired: "qdrant/qdrant:v1.19.1"},
		{name: "another registry's image of the same name", running: "ghcr.io/qdrant/qdrant:v1.19.1", desired: "qdrant/qdrant:v1.19.1"},
		{name: "a tag that has moved", running: "ghcr.io/xynolog/xynolog-worker:local", desired: "ghcr.io/xynolog/xynolog-worker:local", marker: "images-moved"},
		{name: "a tag the runtime no longer has", running: "qdrant/qdrant:v1.19.1", desired: "qdrant/qdrant:v1.19.1", marker: "images-missing", current: true},
		{name: "an image the runtime does not state", desired: "postgres:15.18-alpine" + pinned},
	} {
		for _, rt := range []string{"container", "docker", "podman"} {
			t.Run(rt+": "+c.name, func(t *testing.T) {
				markers := t.TempDir()
				t.Setenv("FAKERT_DIR", markers)
				t.Setenv("FAKERT_STATE_postgres", "running")
				t.Setenv("FAKERT_IMAGE_postgres", c.running)
				if c.marker != "" {
					if err := os.WriteFile(filepath.Join(markers, c.marker), []byte(c.desired+"\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				x := &liveExec{u: NewUI(true), rt: rt}
				if got := x.containerCurrent("xynolog-postgres", c.desired); got != c.current {
					t.Errorf("running %s, wanting %s: current is %v, want %v", c.running, c.desired, got, c.current)
				}
			})
		}
	}

	t.Run("a container that has stopped", func(t *testing.T) {
		for _, rt := range []string{"container", "docker", "podman"} {
			t.Setenv("FAKERT_STATE_postgres", "exited")
			t.Setenv("FAKERT_IMAGE_postgres", "postgres:15.18-alpine"+pinned)
			if (&liveExec{u: NewUI(true), rt: rt}).containerCurrent("xynolog-postgres", "postgres:15.18-alpine"+pinned) {
				t.Errorf("%s: a stopped container is current", rt)
			}
		}
	})
}

// Package images reads what a Xynolog service IMAGE declares about itself.
//
// The image is the thing that actually runs, so it owns these facts. Two
// readers take them from here rather than restating them:
//
//   - the launcher's probe table, gated against this: a census test requires
//     each service's health probe to equal the URL its Dockerfile declares;
//   - the fake runtime, which serves exactly the route the image declares and
//     404s everything else.
//
// The second reader is why this package may NOT read the launcher. A fake
// taught by the code under test agrees with it about a wrong route as
// happily as a right one — which is precisely how a suite stays green while
// every probe is aimed at nothing.
package images

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// superviseProbe matches the health URL a Dockerfile declares, for the
// supervisor that is its entry point. healthCheck matches the HEALTHCHECK that
// has the supervisor ask that same URL for the container runtime.
var (
	superviseProbe = regexp.MustCompile(`\bSUPERVISE_PROBE=(http://localhost:\d+\S*)`)
	healthCheck    = regexp.MustCompile(`(?m)^HEALTHCHECK .*\\\n\s+CMD \["/usr/local/bin/supervise", "--probe"\]$`)
)

// HealthURL returns the URL <root>/<service>/Dockerfile declares, root being a
// checkout of Xynoros/images, and fails when the image declares none, declares
// more than one, or has no HEALTHCHECK that asks it.
func HealthURL(root, service string) (string, error) {
	p := filepath.Join(root, service, "Dockerfile")
	b, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("%s declares no health route: %w", service, err)
	}
	found := superviseProbe.FindAllSubmatch(b, -1)
	if len(found) != 1 {
		return "", fmt.Errorf("%s/Dockerfile declares %d health URLs (SUPERVISE_PROBE), and its supervisor watches one", service, len(found))
	}
	if !healthCheck.Match(b) {
		return "", fmt.Errorf("%s/Dockerfile has no HEALTHCHECK that runs supervise --probe — the image tells the runtime nothing about whether it is up", service)
	}
	return string(found[0][1]), nil
}

// HealthPath is HealthURL's path, which is what a server matches on. A URL that
// names none is refused: a server answers its root whatever its state.
func HealthPath(root, service string) (string, error) {
	u, err := HealthURL(root, service)
	if err != nil {
		return "", err
	}
	_, path, _ := strings.Cut(strings.TrimPrefix(u, "http://"), "/")
	if path == "" {
		return "", fmt.Errorf("%s/Dockerfile declares the health URL %s, which names no route", service, u)
	}
	return "/" + path, nil
}

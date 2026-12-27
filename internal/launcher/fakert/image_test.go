package main

import "testing"

// Each pair is what the launcher asked Apple container 0.11.0 to run and what
// its `inspect` then said of the container's image.
func TestAnImageIsReportedAsAppleContainerReportsIt(t *testing.T) {
	for asked, reported := range map[string]string{
		"postgres:15.18-alpine@sha256:3d0f7584ed7d04e27fa050d6683a74746608faf21f202be78460d679cc56461f":                 "docker.io/library/postgres@sha256:3d0f7584ed7d04e27fa050d6683a74746608faf21f202be78460d679cc56461f",
		"prom/prometheus:v3.9.1@sha256:1f0f50f06acaceb0f5670d2c8a658a599affe7b0d8e78b898c1035653849a702":                "docker.io/prom/prometheus@sha256:1f0f50f06acaceb0f5670d2c8a658a599affe7b0d8e78b898c1035653849a702",
		"quay.io/keycloak/keycloak:26.7.4@sha256:82a77884f3af238beab1e7afd63b5f530e1b5c0590bd7aa60b40a40463e29b2c":      "quay.io/keycloak/keycloak@sha256:82a77884f3af238beab1e7afd63b5f530e1b5c0590bd7aa60b40a40463e29b2c",
		"ghcr.io/xynolog/xynolog-worker:latest@sha256:57c1a39c965220ee9f6bd1376ea279d4146f77eb589fd8ba7daf0e6e61220a5c": "ghcr.io/xynolog/xynolog-worker@sha256:57c1a39c965220ee9f6bd1376ea279d4146f77eb589fd8ba7daf0e6e61220a5c",
		"qdrant/qdrant:v1.19.1": "docker.io/qdrant/qdrant:v1.19.1",
	} {
		if got := imageAsReported("container", asked).reference; got != reported {
			t.Errorf("%s is reported as %s, want %s", asked, got, reported)
		}
	}
}

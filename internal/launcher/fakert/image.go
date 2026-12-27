package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// reportedImage: an image as a runtime reports it.
type reportedImage struct {
	// reference: its name.
	reference string
	// id: what tells it from every other image: Apple container's digest of
	// it, docker's and podman's image ID.
	id string
}

// imageAsReported: how base reports the image it was asked to run as asked.
// Docker says the name back. Apple container and podman write the registry
// out, Docker Hub's `library` with it, and drop a tag that has a digest beside
// it. An ID no name states is made up here from the name.
//
// Written from what the runtimes print, not from how the launcher reads it: a
// fake taught by the code under test would agree with its mistakes.
func imageAsReported(base, asked string) reportedImage {
	name, digest, pinned := strings.Cut(asked, "@")
	registry, _, hasRegistry := strings.Cut(name, "/")
	switch {
	case !hasRegistry:
		name = "docker.io/library/" + name
	case !strings.ContainsAny(registry, ".:") && registry != "localhost":
		name = "docker.io/" + name
	}
	tagged := strings.LastIndex(name, ":") > strings.LastIndex(name, "/")
	switch {
	case pinned && tagged:
		name = name[:strings.LastIndex(name, ":")] + "@" + digest
	case pinned:
		name += "@" + digest
	case !tagged:
		name += ":latest"
	}
	sum := sha256.Sum256([]byte(name))
	id := hex.EncodeToString(sum[:])
	switch base {
	case "container":
		if pinned {
			return reportedImage{name, digest}
		}
		return reportedImage{name, "sha256:" + id}
	case "docker":
		return reportedImage{asked, "sha256:" + id}
	default:
		return reportedImage{name, id}
	}
}

// containerImage: what base's `inspect` says of the image the container name
// runs, which FAKERT_IMAGE_<name minus xynolog-> scripts as it was asked for.
// Unscripted, it says none.
func containerImage(base, name string) reportedImage {
	asked := os.Getenv("FAKERT_IMAGE_" + strings.TrimPrefix(name, "xynolog-"))
	if asked == "" {
		return reportedImage{}
	}
	return imageAsReported(base, asked)
}

// imageHere: what base's `image inspect` says of the image it has under asked.
// One FAKERT_DIR/images-moved lists is another than a container that was
// started from that name runs.
func imageHere(base, asked string) reportedImage {
	image := imageAsReported(base, asked)
	moved, err := os.ReadFile(filepath.Join(os.Getenv("FAKERT_DIR"), "images-moved"))
	if err == nil && slices.Contains(strings.Fields(string(moved)), asked) {
		image.id = imageAsReported(base, asked+"-moved").id
	}
	return image
}

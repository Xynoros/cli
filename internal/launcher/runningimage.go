package launcher

import (
	"encoding/json"
	"strings"

	"github.com/xynolog/cli/internal/launcher/provenance"
)

// runningImage: the image a running container was started from, as its runtime
// reports it.
type runningImage struct {
	name provenance.Reference
	// digest: the digest the runtime knows it by, "" when docker or podman
	// was asked for it by its tag alone.
	digest string
	// id: what imageID says of the same image under the same runtime.
	id string
}

// readRunningImage reads what rt's `inspect` of a container printed. false:
// the container is not running, or that is not what was printed.
//
// Docker reports an image's name as it was asked for. Apple container and
// podman write its registry out and drop a tag that has a digest beside it.
func readRunningImage(rt, inspected string) (runningImage, bool) {
	if rt == "container" {
		var entries []struct {
			Status        string `json:"status"`
			Configuration struct {
				Image struct {
					Reference  string `json:"reference"`
					Descriptor struct {
						Digest string `json:"digest"`
					} `json:"descriptor"`
				} `json:"image"`
			} `json:"configuration"`
		}
		if json.Unmarshal([]byte(inspected), &entries) != nil || len(entries) == 0 || entries[0].Status != "running" {
			return runningImage{}, false
		}
		image := entries[0].Configuration.Image
		return runningImage{name: runtimeReference(image.Reference), digest: image.Descriptor.Digest, id: image.Descriptor.Digest}, true
	}
	var entries []struct {
		Image string `json:"Image"`
		State struct {
			Status string `json:"Status"`
		} `json:"State"`
		Config struct {
			Image string `json:"Image"`
		} `json:"Config"`
	}
	if json.Unmarshal([]byte(inspected), &entries) != nil || len(entries) == 0 || entries[0].State.Status != "running" {
		return runningImage{}, false
	}
	name := runtimeReference(entries[0].Config.Image)
	return runningImage{name: name, digest: name.Digest, id: entries[0].Image}, true
}

// runtimeReference: image as every runtime reads it: one named with neither a
// tag nor a digest is its `latest`.
func runtimeReference(image string) provenance.Reference {
	ref := provenance.ParseReference(image)
	if ref.Tag == "" && ref.Digest == "" {
		ref.Tag = "latest"
	}
	return ref
}

// imageID: what identifies the image rt has here under img: Apple container's
// digest of it, docker's and podman's image ID. false: rt has none, or did not
// say.
func imageID(rt, img string) (string, bool) {
	if rt == "container" {
		out, err := capture(rt, "image", "inspect", img)
		var entries []struct {
			Index struct {
				Digest string `json:"digest"`
			} `json:"index"`
		}
		if err != nil || json.Unmarshal([]byte(out), &entries) != nil || len(entries) == 0 {
			return "", false
		}
		return entries[0].Index.Digest, entries[0].Index.Digest != ""
	}
	out, err := capture(rt, "image", "inspect", "-f", "{{.Id}}", img)
	id := strings.TrimSpace(out)
	return id, err == nil && id != ""
}

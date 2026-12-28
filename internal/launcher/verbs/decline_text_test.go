package verbs

import (
	"encoding/json"
	"testing"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/schematexts"
)

// declineText falls back to the bare code, so nothing but this notices when
// Protocol gains a reason the terminal has no words for.
func TestDeclineTextHasWordsForEveryReason(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas struct {
				JobDeclined struct {
					Properties struct {
						Reason struct {
							Enum []api.JobDeclinedReason `json:"enum"`
						} `json:"reason"`
					} `json:"properties"`
				}
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(schematexts.GatewayOpenAPI), &spec); err != nil {
		t.Fatal(err)
	}
	reasons := spec.Components.Schemas.JobDeclined.Properties.Reason.Enum
	if len(reasons) == 0 {
		t.Fatal("the gateway's schemas state no reason of a JobDeclined")
	}
	for _, reason := range reasons {
		if declineText(reason) == string(reason) {
			t.Errorf("declineText has no words for %q", reason)
		}
	}
}

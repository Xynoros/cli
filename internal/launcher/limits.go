package launcher

// limits.go — the inference ceilings `xynoros status` prints beside each
// model, sourced from the PLATFORM and nowhere else.
//
// The launcher is a bus client here like every other client. Each worker says
// its engine and that engine's limits when it says which jobs it takes, so the
// dispatcher's list of the workers has theirs (Job.Workers), and the librarian
// reports its models' own, on gather: and match:limits-requested. Status never
// asks a provider directly for a ceiling — Anthropic's /v1/models and Ollama's
// /api/tags are still probed elsewhere in status, but only for the runtime
// facts the platform does not publish (install/load state, key visibility,
// model identity). Platform data flows through the platform surface, in
// every language; that is what putting it in the SDK is for.
//
// Absence is the normal answer, not an error: no stack, no session, a service
// down, a provider it could not reach — all of them mean the row
// renders exactly as it did before. Status says what it knows and stays
// silent about the rest.

import (
	"context"
	"strconv"
	"sync"
	"time"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
)

// statusCeilingTimeout bounds each bus request status makes. A verb waits 30
// seconds for its reply — right for a verb whose whole job is the exchange,
// and far too long for a decoration on a report: a wedged service would
// stall `xynoros status` for half a minute. Matched to the other status
// probes, which give a live fact 2–3 seconds to arrive or go unreported. The
// requests run concurrently, so this is also the wait for all of them.
const statusCeilingTimeout = 3 * time.Second

// modelCeilings maps an engine, by its provider and model, to the ceilings
// the platform discovered for it — the granularity the inference clients
// discover at.
type modelCeilings map[string]api.InferenceLimits

func ceilingKey(provider, model string) string { return provider + "\x00" + model }

// fetchModelCeilings asks who works here and with which engines, and the
// librarian for its models' limits, and indexes what they report. A nil or
// partial result is the answer for every unhappy path, and callers need not
// tell them apart: "no ceiling to show" is one outcome however it arose.
func fetchModelCeilings(u *UI, st *StackState) modelCeilings {
	if st == nil {
		return nil
	}
	base, err := GatewayBase(st)
	if err != nil {
		return nil
	}
	// The same session every verb holds, renewed as theirs is. No session
	// means no report, and no refusal printed: status never prompts and never
	// resolves secrets.
	sess, err := resume(u, StackKey(st), base, nil)
	if err != nil {
		return nil
	}
	defer sess.Close()
	platform := sess.Client()
	if platform.Reached() != nil {
		return nil
	}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = modelCeilings{}
	)
	ask := func(report func(ctx context.Context) []api.EngineLimits) {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(platform.Context(), statusCeilingTimeout)
			defer cancel()
			reported := report(ctx)
			mu.Lock()
			defer mu.Unlock()
			for _, r := range reported {
				out[ceilingKey(string(r.Engine.Provider), r.Engine.Model)] = r.Limits
			}
		})
	}
	ask(func(ctx context.Context) []api.EngineLimits {
		accounts, err := platform.Job.Workers(ctx)
		if err != nil {
			return nil
		}
		return workersLimits(accounts)
	})
	for _, op := range bus.LimitsOperations {
		ask(func(ctx context.Context) []api.EngineLimits {
			r, err := xynolog.Request(ctx, platform.Wire, op, api.InferenceLimitsRequest{})
			if err != nil {
				return nil
			}
			return r.Response.Limits
		})
	}
	wg.Wait()
	return out
}

// workersLimits: the engine and the limits of each worker of accounts that
// said both. One that uses no model has neither, and one whose provider has
// not said its model's limits has no limits.
func workersLimits(accounts []api.JobWorkersOfAccount) []api.EngineLimits {
	var out []api.EngineLimits
	for _, account := range accounts {
		for _, worker := range account.Workers {
			if worker.Engine != nil && worker.Limits != nil {
				out = append(out, api.EngineLimits{Engine: *worker.Engine, Limits: *worker.Limits})
			}
		}
	}
	return out
}

// ceilingCell renders one model's ceilings. Wording matches react-ui's
// CollaborationPanel's, so the same model reads the same in the terminal and
// in an application; the shared-window sentinel is the schema's own
// (maxOutputTokens === contextTokens means one window, not two ceilings).
func ceilingCell(l api.InferenceLimits) string {
	if l.MaxOutputTokens == l.ContextTokens {
		return formatTokens(l.ContextTokens) + " window"
	}
	return formatTokens(l.ContextTokens) + " in / " + formatTokens(l.MaxOutputTokens) + " out"
}

// formatTokens reads a token count as a ceiling — "200K" carries the meaning
// a bare 200000 makes the reader compute — without rounding one away: a
// 128000 window must never display as 130K.
func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return trimUnit(float64(n)/1_000_000) + "M"
	case n >= 1_000:
		return trimUnit(float64(n)/1_000) + "K"
	default:
		return strconv.Itoa(n)
	}
}

func trimUnit(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}

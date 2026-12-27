package verbs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	launcher "github.com/xynolog/cli/internal/launcher"
	"github.com/xynolog/cli/internal/launcher/harness"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/bus"
	"github.com/xynolog/sdk/go/xynologtest"
)

// `xynolog yield --delegate`, in process against the faulty transport: it
// gathers the context, creates a yield job from it, and follows the job to
// its end. The upload form sends bytes over the gateway's HTTP content route,
// which the transport seam does not carry: it stays end-to-end, in
// launcher_test.go.

// gatheredSource is what the gateway gathers for res-src.
var gatheredSource = json.RawMessage(`{"metadata":{},"focus":{"kind":"resource","resource":{"@context":"https://schema.org/","@id":"res-src","name":"Source","representations":[]}},"graph":{"nodes":[],"edges":[]}}`)

var (
	gathering = bus.GatherResourceRequested.Request().Channel()
	creating  = bus.JobCreate.Request().Channel()
)

// delegated runs yield --delegate res-src with more args against fake, which
// gathers res-src's context and creates job-1. Once the job is created, the
// job's end is delivered. It gives the exit code and everything printed.
func delegated(t *testing.T, fake *xynologtest.FaultyTransport, end xynolog.Frame, more ...string) (int, string) {
	t.Helper()
	fake.QueueReply(gathering, gatheredSource)
	fake.QueueReply(creating, yieldJob("pending", 1, ``))
	args := append([]string{"--delegate", "res-src", "--storage-uri", "file://generated/out.md", "--title", "Derived"}, more...)
	var code int
	created, ended := false, false
	out, errOut := harness.CaptureOutput(t, func() {
		done := make(chan int, 1)
		go func() { done <- Yield(args) }()
		// The job's events are followed from before it is created, so its end is heard however soon it comes.
		if created = within(func() bool { return len(requestsOf(fake, creating)) > 0 }); !created {
			return
		}
		fake.Deliver(end)
		select {
		case code = <-done:
			ended = true
		case <-time.After(5 * time.Second):
		}
	})
	if !created || !ended {
		t.Fatalf("yield --delegate created its job: %v; ended with it: %v\n%s%s", created, ended, out, errOut)
	}
	return code, out + errOut
}

// requestsOf is every request a verb sent on channel, in order.
func requestsOf(fake *xynologtest.FaultyTransport, channel bus.Channel) []xynologtest.RequestLogEntry {
	var on []xynologtest.RequestLogEntry
	for _, request := range fake.RequestLog() {
		if request.Channel == channel {
			on = append(on, request)
		}
	}
	return on
}

// yieldParams is what job-1 is asked for, as everybody is told it.
const yieldParams = `{"resourceId":"res-src","yields":"resource","storageUri":"file://generated/out.md","title":"Derived"}`

// yieldJob is job-1, a yield job on res-src, as the queue has it.
func yieldJob(status string, revision int, more string) json.RawMessage {
	return jobJSON("yield", yieldParams, status, revision, more)
}

// yielded is job-1's end once it is done: announced as complete, with more.
func yielded(more string) xynolog.Frame {
	return announced(yieldJob("complete", 3, jobHeld+jobEnded+more))
}

func TestYieldDelegateGathersCreatesAndFollowsItsJobInProcess(t *testing.T) {
	fake, restore := withFake(t)
	defer restore()
	completed := yielded(`,"result":{"truncated":false,"citations":0,"citationsDropped":0},"made":{"resourceId":"res-new","resourceName":"Derived"}`)

	code, out := delegated(t, fake, completed, "--task", "summary")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	harness.MustContainAll(t, "output", out, "Generating", "Yielded", "res-new", "Derived")

	// The gather names its traversal: with none, the librarian would be asked for no resources at all.
	gathers := requestsOf(fake, gathering)
	if len(gathers) != 1 {
		t.Fatalf("gathered %d times, want once", len(gathers))
	}
	harness.MustContainAll(t, "gather", string(gathers[0].Payload), `"resourceId":"res-src"`, `"depth":2`, `"maxResources":10`, `"includeContent":true`, `"includeSummary":true`)

	// The job is a yield job: what it is asked to make, and the context it is made from.
	creates := requestsOf(fake, creating)
	if len(creates) != 1 {
		t.Fatalf("created %d jobs, want one", len(creates))
	}
	asked := string(creates[0].Payload)
	harness.MustContainAll(t, "job:create", asked, `"jobType":"yield"`, `"yields":"resource"`, `"storageUri":"file://generated/out.md"`, `"title":"Derived"`, `"task":"summary"`, `"context"`, `"@id":"res-src"`)
	// The dispatcher derives the job's resource from its context's focus: the command names none.
	var command map[string]json.RawMessage
	if err := json.Unmarshal(creates[0].Payload, &command); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"resourceId", "referenceId"} {
		if _, carried := command[gone]; carried {
			t.Errorf("job:create carries %s; the context's focus is what names the resource:\n%s", gone, asked)
		}
	}
}

// A decline completes the job and makes nothing: no resource is at the
// storage URI, so the command fails, saying why.
func TestYieldDelegateReportsADeclineInProcess(t *testing.T) {
	fake, restore := withFake(t)
	defer restore()
	declined := yielded(`,"result":{"declined":true,"reason":"encrypted"}`)

	code, out := delegated(t, fake, declined)
	if code == 0 {
		t.Fatalf("a declined job produced nothing, and the command succeeded\n%s", out)
	}
	harness.MustContainAll(t, "decline", out, "encrypted", "this PDF is password-protected")
	if strings.Contains(out, "Generation failed") {
		t.Errorf("a decline is not a failure:\n%s", out)
	}
}

// A job that completes with no resource made for it, or with what another kind
// of job reports, is no success: a script that goes on would find nothing.
func TestYieldDelegateRefusesAnEndThatMadeNoResource(t *testing.T) {
	for _, c := range []struct{ name, more, says string }{
		{"nothing was made", ``, "Job job-1 completed with no resource made for it"},
		{"a mark job's result", `,"result":{"found":2}`, "Job job-1 completed with the result of another kind of job"},
		{"what became of a text", `,"result":{"anchoredText":"added","contentChecksum":"` + strings.Repeat("a", 64) + `"}`, "Job job-1 completed with the result of another kind of job"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, restore := withFake(t)
			defer restore()
			code, out := delegated(t, fake, yielded(c.more))
			if code == 0 || strings.Contains(out, "Yielded") {
				t.Fatalf("exit %d, claiming a resource that is not there\n%s", code, out)
			}
			harness.MustContainAll(t, "end", out, c.says, "What the job did:  xynolog browse res-src")
		})
	}
}

// A job that was cancelled ends the command as soon as the dispatcher says so:
// the launcher's stream names the channel it says it on.
func TestYieldDelegateHearsTheDispatcherEndItsJob(t *testing.T) {
	fake, restore := withFake(t)
	defer restore()
	var named []bus.Channel
	defer launcher.UseTransport(func(config xynolog.HTTPTransportConfig) xynolog.Transport {
		named = config.Channels
		return fake
	})()
	cancelled := announced(yieldJob("cancelled", 2, jobEnded+`,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`))

	code, out := delegated(t, fake, cancelled)
	if code == 0 {
		t.Fatalf("a cancelled job made nothing, and the command succeeded\n%s", out)
	}
	harness.MustContainAll(t, "end", out, "The job was cancelled", "What the job did:  xynolog browse res-src")
	if !slices.Contains(named, cancelled.Channel) {
		t.Errorf("the stream names %v, and not %s", named, cancelled.Channel)
	}
}

// A job that fails for good fails the command, with the job's own words.
func TestYieldDelegateReportsAJobThatFailsInProcess(t *testing.T) {
	fake, restore := withFake(t)
	defer restore()
	failed := announced(yieldJob("failed", 3, jobHeld+jobEnded+`,"error":"model refused"`))

	code, out := delegated(t, fake, failed)
	if code == 0 {
		t.Fatalf("a failed job must fail the command\n%s", out)
	}
	harness.MustContainAll(t, "failure", out, "Generation failed", "model refused")
}

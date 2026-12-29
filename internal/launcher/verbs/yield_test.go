package verbs

import (
	"encoding/json"
	"fmt"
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
	code, out, errOut := toItsEnd(t, fake, end, func() int { return Yield(args) })
	return code, out + errOut
}

// marking is delegated for mark --delegate res-1, of highlights.
func marking(t *testing.T, fake *xynologtest.FaultyTransport, end xynolog.Frame, more ...string) (code int, out, errOut string) {
	t.Helper()
	fake.QueueReply(creating, markJob("pending", 1, ``))
	args := append([]string{"--delegate", "res-1", "--motivation", "highlighting"}, more...)
	return toItsEnd(t, fake, end, func() int { return Mark(args) })
}

// toItsEnd runs verb, which creates job-1, and delivers the job's end once it
// has. It gives the exit code, and what was printed to each stream.
func toItsEnd(t *testing.T, fake *xynologtest.FaultyTransport, end xynolog.Frame, verb func() int) (code int, out, errOut string) {
	t.Helper()
	created, ended := false, false
	out, errOut = harness.CaptureOutput(t, func() {
		done := make(chan int, 1)
		go func() { done <- verb() }()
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
		t.Fatalf("the verb created its job: %v; ended with it: %v\n%s%s", created, ended, out, errOut)
	}
	return code, out, errOut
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

// How a job ended is one thing, and what is there by the record another: a
// resource that was made is named, and the exit code is by whether it is
// there, in either output format.
func TestYieldDelegateGoesByWhatIsThere(t *testing.T) {
	const made = `,"made":{"resourceId":"res-new","resourceName":"Derived"}`
	for _, c := range []struct {
		name, more string
		code       int
		says       []string
	}{
		{"made", `,"result":{"truncated":false,"citations":0,"citationsDropped":0}` + made, 0, []string{"Yielded file://generated/out.md → res-new Derived"}},
		{"made, and cut off", `,"result":{"truncated":true,"citations":0,"citationsDropped":0}` + made, 0, []string{"Yielded file://generated/out.md → res-new Derived", "It is cut off: the work stopped at its length limit."}},
		{"made, and declined all the same", `,"result":{"declined":true,"reason":"encrypted"}` + made, 0, []string{"Yielded file://generated/out.md → res-new Derived", "Declined all the same (encrypted): this PDF is password-protected"}},
		{"declined", `,"result":{"declined":true,"reason":"encrypted"}`, 1, []string{"Declined (encrypted): this PDF is password-protected", "Nothing was written to file://generated/out.md."}},
		{"declined, a scan in a language nothing reads", `,"result":{"declined":true,"reason":"language-not-taken"}`, 1, []string{"Declined (language-not-taken): this PDF is a scan in a language whose text cannot be recognized", "Nothing was written to file://generated/out.md."}},
	} {
		for _, format := range [][]string{nil, {"--json"}} {
			t.Run(strings.Join(append([]string{c.name}, format...), " "), func(t *testing.T) {
				fake, restore := withFake(t)
				defer restore()
				code, out := delegated(t, fake, yielded(c.more), format...)
				if code != c.code {
					t.Errorf("exit %d, want %d\n%s", code, c.code, out)
				}
				if format == nil {
					harness.MustContainAll(t, "end", out, c.says...)
				}
				if whole := !strings.Contains(c.more, `"truncated":true`); whole && strings.Contains(out, "cut off") {
					t.Errorf("a resource that is whole is said to be cut off:\n%s", out)
				}
				if c.code == 0 && strings.Contains(out, "Nothing was written") {
					t.Errorf("a resource is there, and nothing is said to be written:\n%s", out)
				}
			})
		}
	}
}

// A job can fail, or be cancelled, once something was made for it. What the
// record has is said with the end: whoever asks again would make it twice.
func TestWhatWasMadeBeforeAJobFailedOrWasCancelledIsSaid(t *testing.T) {
	const failed, stopped = `,"error":"model refused"`, `,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`
	for _, c := range []struct{ status, more, says string }{
		{"failed", failed, "Generation failed: model refused"},
		{"cancelled", stopped, "Generation failed: The job was cancelled"},
	} {
		t.Run("a resource, "+c.status, func(t *testing.T) {
			fake, restore := withFake(t)
			defer restore()
			end := announced(yieldJob(c.status, 3, jobHeld+jobEnded+c.more+`,"made":{"resourceId":"res-new","resourceName":"Derived"}`))
			code, out := delegated(t, fake, end)
			if code == 0 {
				t.Errorf("a job that %s did not fail the command\n%s", c.status, out)
			}
			harness.MustContainAll(t, "end", out, c.says, "It had made a resource, which is there: res-new Derived", "What the job did:  xynolog browse res-src")
		})
	}
	for _, c := range []struct {
		status, more string
		made         int
		says         string
	}{
		{"failed", failed, 2, "It had made 2 annotations, which are there"},
		{"cancelled", stopped, 1, "It had made 1 annotation, which is there"},
		{"failed", failed, 0, ""},
	} {
		t.Run(fmt.Sprintf("%d annotations, %s", c.made, c.status), func(t *testing.T) {
			fake, restore := withFake(t)
			defer restore()
			end := announced(markJob(c.status, 3, jobHeld+jobEnded+c.more+fmt.Sprintf(`,"made":{"annotations":%d}`, c.made)))
			code, out, errOut := marking(t, fake, end)
			if code == 0 {
				t.Errorf("a job that %s did not fail the command\n%s%s", c.status, out, errOut)
			}
			harness.MustContainAll(t, "end", errOut, "Annotation failed", c.says, "What the job did:  xynolog browse res-1 --annotations")
			if c.made == 0 && strings.Contains(errOut, "It had made") {
				t.Errorf("nothing was made, and something is said to be:\n%s", errOut)
			}
		})
	}
}

// With --json, stdout is the job and nothing else: what a verb says on the way
// is on stderr, so that jq reads the one and a person the other.
func TestTheJSONOfADelegatedVerbIsAllOfItsStdout(t *testing.T) {
	analyzing := strings.Replace(jobHeld, `"progress":{}`, `"progress":{"percentage":100,"message":{"code":"analyzing"}}`, 1)
	fake, restore := withFake(t)
	defer restore()
	code, out, errOut := marking(t, fake, announced(markJob("complete", 3, analyzing+jobEnded+`,"made":{"annotations":2},"result":{"found":2}`)), "--json")
	var job struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &job); err != nil || code != 0 || job.Status != "complete" {
		t.Errorf("exit %d, and stdout is not the job, whole and alone (%v):\n%s", code, err, out)
	}
	harness.MustContainAll(t, "stderr", errOut, "Annotating res-1", "job-1", "Analyzing text")
}

// A mark job that declined may have annotated in an attempt before: what the
// record has is said, and the command fails in either format.
func TestMarkDelegateSaysWhatADeclinedJobHadMade(t *testing.T) {
	for _, format := range [][]string{nil, {"--json"}} {
		fake, restore := withFake(t)
		code, out, errOut := marking(t, fake, announced(markJob("complete", 3, jobHeld+jobEnded+`,"made":{"annotations":2},"result":{"declined":true,"reason":"empty"}`)), format...)
		restore()
		if code == 0 {
			t.Errorf("%v: a declined job did not fail the command\n%s%s", format, out, errOut)
		}
		if format == nil {
			harness.MustContainAll(t, "end", errOut, "Declined (empty)", "It had made 2 annotations, which are there")
			if strings.Contains(errOut, "Nothing was annotated") {
				t.Errorf("two annotations are there, and nothing is said to be annotated:\n%s", errOut)
			}
		}
	}
}

// A linking job says where it may have missed something, and the command does.
func TestMarkDelegateSaysWhereTheWorkMayBeIncomplete(t *testing.T) {
	for _, c := range []struct {
		name, result string
		says         []string
	}{
		{"both", `{"found":2,"underReportedPieces":2,"uncheckedPieces":1}`, []string{"It may be incomplete: in 2 pieces of the text more was counted than was found; 1 piece could not be checked."}},
		{"under-reported", `{"found":2,"underReportedPieces":1}`, []string{"It may be incomplete: in 1 piece of the text more was counted than was found."}},
		{"unchecked", `{"found":2,"uncheckedPieces":3}`, []string{"It may be incomplete: 3 pieces could not be checked."}},
		{"neither", `{"found":2}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake, restore := withFake(t)
			defer restore()
			code, out, errOut := marking(t, fake, announced(markJob("complete", 3, jobHeld+jobEnded+`,"made":{"annotations":2},"result":`+c.result)))
			if code != 0 {
				t.Errorf("exit %d\n%s%s", code, out, errOut)
			}
			harness.MustContainAll(t, "end", out, append(c.says, "Marked res-1: created 2 highlights (2 found)")...)
			if c.says == nil && strings.Contains(out, "incomplete") {
				t.Errorf("work that is whole is said to be incomplete:\n%s", out)
			}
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

package verbs

// A delegated job's answer, through the one mapping job_status gives and
// tasks/get will (LAUNCHER-MCP §Delegated jobs as MCP Tasks), and a
// delegation whose call is cancelled.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	launcher "github.com/xynolog/cli/internal/launcher"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
	"github.com/xynolog/sdk/go/xynologtest"
)

// markJob is job-1, a mark job on res-1, as the queue has it.
func markJob(status string, revision int, more string) json.RawMessage {
	return jobJSON("mark", `{"resourceId":"res-1","motivation":"highlighting"}`, status, revision, more)
}

// markMade is a mark job's end, with the annotations the record has of it.
const markMade = jobHeld + jobEnded + `,"made":{"annotations":2}`

func TestMCPJobStatusAnswersEachStateThroughTheOneMapping(t *testing.T) {
	for _, c := range []struct {
		name, status, more string
		want               map[string]any
		failed             string
	}{
		{"pending", "pending", ``, map[string]any{"status": "working"}, ""},
		{"running, before its first progress", "running", jobHeld + jobHeard, map[string]any{"status": "working"}, ""},
		{"running, with its last progress", "running", strings.Replace(jobHeld, `"progress":{}`, `"progress":{"percentage":40,"message":{"code":"analyzing"}}`, 1) + jobHeard, map[string]any{"status": "working", "statusMessage": "Analyzing text"}, ""},
		{"complete, with what was made for it and its result", "complete", markMade + `,"result":{"found":3}`, map[string]any{"status": "completed", "result": map[string]any{"found": 3}, "made": map[string]any{"annotations": 2}}, ""},
		{"complete, its holder having said nothing of it", "complete", markMade, map[string]any{"status": "completed", "made": map[string]any{"annotations": 2}}, ""},
		{"cancelled", "cancelled", jobEnded + `,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`, map[string]any{"status": "cancelled"}, ""},
		{"cancelled, with what was made for it before", "cancelled", markMade + `,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`, map[string]any{"status": "cancelled", "made": map[string]any{"annotations": 2}}, ""},
		{"failed, in the holder's words", "failed", jobHeld + jobEnded + `,"error":"the model refused"`, nil, "Job job-1 failed: the model refused"},
		{"failed, with what was made for it before", "failed", markMade + `,"error":"the model refused"`, nil, "Job job-1 failed: the model refused\nIt had made 2 annotations, which are there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, fake, _ := mcpFixture(t)
			fake.QueueReply(bus.JobStatusRequested.Request().Channel(), markJob(c.status, 1, c.more))
			result := callTool(t, cs, "job_status", map[string]any{"jobId": "job-1"})
			if c.failed != "" {
				// A job's failure is the tool's, never a protocol error.
				if !result.IsError || !strings.Contains(said(result), c.failed) {
					t.Fatalf("a failed job did not answer as the tool's error with the worker's words:\n%s", said(result))
				}
				return
			}
			if result.IsError {
				t.Fatalf("job_status refused:\n%s", said(result))
			}
			c.want["jobId"] = "job-1"
			if written, wanted := jsonText(structured(t, result)), jsonText(c.want); written != wanted {
				t.Errorf("the answer is %s, want %s", written, wanted)
			}
		})
	}
}

// A job that is another person's, and one the queue no longer keeps, are
// unknown, said alike: an id the caller was not given reveals nothing.
func TestMCPAJobThatIsNotTheCallersIsUnknown(t *testing.T) {
	t.Run("another person's", func(t *testing.T) {
		cs, fake, _ := mcpFixture(t)
		another := strings.Replace(string(markJob("running", 1, jobHeld+jobHeard)), "users:t", "users:someone-else", 1)
		fake.QueueReply(bus.JobStatusRequested.Request().Channel(), json.RawMessage(another), json.RawMessage(another))
		for _, tool := range []string{"job_status", "job_cancel"} {
			result := callTool(t, cs, tool, map[string]any{"jobId": "job-1"})
			if !result.IsError || !strings.Contains(said(result), "No job job-1 is known") {
				t.Errorf("%s answered another person's job:\n%s", tool, said(result))
			}
		}
		if cancels := requestsOf(fake, bus.JobCancelRequested.Request().Channel()); len(cancels) != 0 {
			t.Errorf("another person's job was cancelled")
		}
	})
	t.Run("one retention deleted", func(t *testing.T) {
		cs, fake, _ := mcpFixture(t)
		fake.RefuseWhen(refusing(bus.JobStatusRequested.Request().Channel(), `{"code":"not-found","message":"no job job-1"}`))
		result := callTool(t, cs, "job_status", map[string]any{"jobId": "job-1"})
		if !result.IsError || !strings.Contains(said(result), "No job job-1 is known") {
			t.Errorf("a job the queue no longer keeps was not unknown:\n%s", said(result))
		}
	})
}

// A delegation answers its job's completion; a cancelled call cancels its
// job.
func TestMCPADelegationAnswersItsCompletionAndACancelledCallCancelsItsJob(t *testing.T) {
	creating := bus.JobCreate.Request().Channel()
	params := map[string]any{"motivation": "highlighting"}

	t.Run("completed", func(t *testing.T) {
		cs, fake, _ := mcpFixture(t)
		fake.QueueReply(creating, markJob("pending", 1, ``))
		answered := make(chan *mcp.CallToolResult, 1)
		failed := make(chan error, 1)
		go func() {
			result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "mark_delegate", Arguments: map[string]any{"resourceId": "res-1", "params": params}})
			if err != nil {
				failed <- err
				return
			}
			answered <- result
		}()
		if !within(func() bool { return len(requestsOf(fake, creating)) > 0 }) {
			t.Fatal("the job was never created")
		}
		fake.Deliver(announced(markJob("complete", 3, markMade)))
		select {
		case err := <-failed:
			t.Fatalf("mark_delegate: a protocol error, where a tool answers its own: %v", err)
		case result := <-answered:
			if result.IsError {
				t.Fatalf("mark_delegate refused:\n%s", said(result))
			}
			if got := structured(t, result); got["status"] != "complete" || jsonText(got["made"]) != `{"annotations":2}` {
				t.Errorf("the job answered is %v", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("mark_delegate did not answer its job's completion")
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		_, fake, _ := mcpFixture(t)
		heard := make(chan string, 16)
		cs := mcpClientWith(t, &mcp.ClientOptions{ProgressNotificationHandler: func(_ context.Context, request *mcp.ProgressNotificationClientRequest) {
			heard <- request.Params.Message
		}})
		fake.QueueReply(creating, markJob("pending", 1, ``))
		fake.QueueReply(bus.JobCancelRequested.Request().Channel(), json.RawMessage(`{"accepted":true,"job":`+string(markJob("cancelled", 2, jobEnded+`,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`))+`}`))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		call := &mcp.CallToolParams{Name: "mark_delegate", Arguments: map[string]any{"resourceId": "res-1", "params": params}}
		call.SetProgressToken("delegation-1")
		go func() { _, _ = cs.CallTool(ctx, call) }()
		// The job is known by its id once its creation is answered, which the
		// call's progress says.
		select {
		case message := <-heard:
			if !strings.Contains(message, "job-1") {
				t.Fatalf("the first progress is %q, not the job's creation", message)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no progress was heard of the job's creation")
		}
		cancel()
		cancelling := bus.JobCancelRequested.Request().Channel()
		if !within(func() bool { return len(requestsOf(fake, cancelling)) > 0 }) {
			t.Fatal("a cancelled call left its job running")
		}
		if payload := string(requestsOf(fake, cancelling)[0].Payload); !strings.Contains(payload, `"jobId":"job-1"`) {
			t.Errorf("the cancellation was not of job-1: %s", payload)
		}
	})
}

// A delegation whose job failed or was cancelled once something was made for it
// says so with its error: an application that asks again would make it twice.
func TestMCPADelegationSaysWhatItsJobHadMadeBeforeItFailedOrWasCancelled(t *testing.T) {
	const stopped = `,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`
	for _, c := range []struct{ status, more, says string }{
		{"failed", `,"error":"the model refused"`, "Job job-1 failed: the model refused\nIt had made a resource, which is there: res-new Derived"},
		{"cancelled", stopped, "Job job-1 was cancelled.\nIt had made a resource, which is there: res-new Derived"},
	} {
		t.Run(c.status, func(t *testing.T) {
			cs, fake, _ := mcpFixture(t)
			fake.QueueReply(bus.GatherRequested.Request().Channel(), gatheredSource)
			fake.QueueReply(creating, yieldJob("pending", 1, ``))
			answered := make(chan string, 1)
			go func() {
				result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "yield_generate", Arguments: map[string]any{
					"resourceId": "res-1", "annotationId": "ann-1", "title": "Derived", "storageUri": "file://generated/out.md"}})
				switch {
				case err != nil:
					answered <- "a protocol error: " + err.Error()
				case !result.IsError:
					answered <- "no error: " + said(result)
				default:
					answered <- said(result)
				}
			}()
			if !within(func() bool { return len(requestsOf(fake, creating)) > 0 }) {
				t.Fatal("the job was never created")
			}
			fake.Deliver(announced(yieldJob(c.status, 3, jobHeld+jobEnded+c.more+`,"made":{"resourceId":"res-new","resourceName":"Derived"}`)))
			select {
			case text := <-answered:
				if text != c.says {
					t.Errorf("answered %q, want %q", text, c.says)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("yield_generate did not answer its job's end")
			}
		})
	}
}

// A call can be cancelled while its job is being asked for. What was asked stays
// asked, so the answer is waited for: it names the job that is to be stopped.
func TestMCPACallCancelledBeforeItsJobIsNamedCancelsItOnceItIs(t *testing.T) {
	creating, cancelling := bus.JobCreate.Request().Channel(), bus.JobCancelRequested.Request().Channel()
	gatewayFixture(t, newGatewayStub(t, func(string) bool { return true }))
	fake := xynologtest.NewFaultyTransport(xynologtest.FaultyConfig{
		Channels: bus.BridgedChannels,
		// The job's creation is answered below, by hand.
		Schedule: []xynologtest.FaultAction{xynologtest.DropReply{}, xynologtest.Deliver{}},
	})
	t.Cleanup(launcher.UseTransport(func(xynolog.HTTPTransportConfig) xynolog.Transport { return fake }))
	cs := mcpClient(t)
	fake.QueueReply(creating, markJob("pending", 1, ``))
	fake.QueueReply(cancelling, json.RawMessage(`{"accepted":true,"job":`+string(markJob("cancelled", 2, jobEnded+`,"cancelRequested":{"by":"did:web:example.org:users:t","at":"2026-10-26T00:00:01Z"}`))+`}`))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan struct{})
	go func() {
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "mark_delegate", Arguments: map[string]any{"resourceId": "res-1", "params": map[string]any{"motivation": "highlighting"}}})
		close(answered)
	}()
	if !within(func() bool { return len(requestsOf(fake, creating)) > 0 }) {
		t.Fatal("the job was never asked for")
	}
	cancel()
	<-answered
	// The server hears of the cancelling after its client does.
	time.Sleep(printing)
	if len(requestsOf(fake, cancelling)) != 0 {
		t.Fatal("a job that nobody named yet was cancelled")
	}
	fake.Deliver(xynolog.Frame{
		Channel:  bus.JobCreate.Replies().Result,
		Envelope: api.Envelope{CorrelationId: requestsOf(fake, creating)[0].CorrelationId},
		Payload:  json.RawMessage(`{"response":` + string(markJob("pending", 1, ``)) + `}`),
	})
	if !within(func() bool { return len(requestsOf(fake, cancelling)) > 0 }) {
		t.Fatal("a call cancelled while its job was asked for left the job running")
	}
	if payload := string(requestsOf(fake, cancelling)[0].Payload); !strings.Contains(payload, `"jobId":"job-1"`) {
		t.Errorf("the cancellation was not of job-1: %s", payload)
	}
}

// A job whose asking nobody answered may have been asked for all the same, and
// who asks again is to know it.
func TestMCPADelegationNobodyAnsweredSaysItsJobMayBeAskedFor(t *testing.T) {
	gatewayFixture(t, newGatewayStub(t, func(string) bool { return true }))
	t.Cleanup(launcher.UseTransport(func(xynolog.HTTPTransportConfig) xynolog.Transport { return unanswered() }))
	result := callTool(t, mcpClient(t), "mark_delegate", map[string]any{"resourceId": "res-1", "params": map[string]any{"motivation": "highlighting"}})
	if text := said(result); !result.IsError || !strings.Contains(text, "timed out") || !strings.Contains(text, "The job may have been asked for all the same.") {
		t.Errorf("mark_delegate answered (error: %v):\n%s", result.IsError, text)
	}
}

// yield_generate's job says that it yields a resource: the caller, whose
// tool has no such argument, does not.
func TestMCPAGenerationsJobYieldsAResource(t *testing.T) {
	cs, fake, _ := mcpFixture(t)
	generatedByTool(t, cs, fake, map[string]any{
		"resourceId": "res-1", "annotationId": "ann-1", "title": "Derived", "storageUri": "file://generated/out.md"})
	if asked := string(requestsOf(fake, creating)[0].Payload); !strings.Contains(asked, `"yields":"resource"`) {
		t.Errorf("the job does not say what it yields:\n%s", asked)
	}
}

// generatedByTool calls yield_generate with args, and has its job done.
func generatedByTool(t *testing.T, cs *mcp.ClientSession, fake *xynologtest.FaultyTransport, args map[string]any) {
	t.Helper()
	fake.QueueReply(bus.GatherRequested.Request().Channel(), gatheredSource)
	fake.QueueReply(creating, yieldJob("pending", 1, ``))
	answered := make(chan string, 1)
	go func() {
		result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "yield_generate", Arguments: args})
		if err != nil {
			answered <- err.Error()
			return
		}
		answered <- said(result)
	}()
	if !within(func() bool { return len(requestsOf(fake, creating)) > 0 }) {
		select {
		case text := <-answered:
			t.Fatalf("the job was never created:\n%s", text)
		default:
			t.Fatal("the job was never created")
		}
	}
	fake.Deliver(yielded(`,"made":{"resourceId":"res-new","resourceName":"Derived"}`))
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		t.Fatal("yield_generate did not answer its job's completion")
	}
}

// job_cancel answers whether the job stops for it, and the job as it stands:
// one that is over is not stopped, and the job says how it ended.
func TestMCPJobCancelAnswersWhetherItIsStoppedAndTheJob(t *testing.T) {
	cs, fake, _ := mcpFixture(t)
	over := markJob("complete", 3, markMade)
	fake.QueueReply(bus.JobStatusRequested.Request().Channel(), over)
	fake.QueueReply(bus.JobCancelRequested.Request().Channel(), json.RawMessage(`{"accepted":false,"job":`+string(over)+`}`))
	result := callTool(t, cs, "job_cancel", map[string]any{"jobId": "job-1"})
	if result.IsError {
		t.Fatalf("job_cancel refused:\n%s", said(result))
	}
	answer := structured(t, result)
	job, _ := answer["job"].(map[string]any)
	if answer["accepted"] != false || job["status"] != "complete" {
		t.Errorf("the answer is %v, want a job that is complete, not accepted", answer)
	}
}

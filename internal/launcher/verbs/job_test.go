package verbs

// What a delegated job is asked with, read from the spec, and what is said of
// it as it goes and once it ends.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xynolog/cli/internal/launcher/harness"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
)

// jobJSON is job-1 as the queue has it, asked for by the fixture's signed-in
// person: of a kind, in a status, at a revision, with that status's own members.
func jobJSON(jobType, params, status string, revision int, more string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"status":%q,"metadata":{"id":"job-1","type":%q,"userId":"did:web:example.org:users:t","created":"2026-10-26T00:00:00Z","revision":%d,"retryCount":0,"maxRetries":1},"params":%s%s}`,
		status, jobType, revision, params, more))
}

// What the statuses of a job have besides: who has it, how far they are, and
// when it ended.
const (
	jobHeld  = `,"attempt":1,"holder":"did:web:example.org:agents:w","startedAt":"2026-10-26T00:00:01Z","progress":{}`
	jobHeard = `,"heardAt":"2026-10-26T00:00:01Z"`
	jobEnded = `,"completedAt":"2026-10-26T00:00:02Z"`
)

// announced is the dispatcher's word that a job stands as job.
func announced(job json.RawMessage) xynolog.Frame {
	return xynolog.Frame{Channel: bus.JobAnnounce.Channel(), Payload: json.RawMessage(`{"jobId":"job-1","job":` + string(job) + `}`)}
}

// jobOf reads a job as one of api.Job's members.
func jobOf(t *testing.T, written json.RawMessage) any {
	t.Helper()
	var job api.Job
	if err := json.Unmarshal(written, &job); err != nil {
		t.Fatal(err)
	}
	held, err := job.Member()
	if err != nil {
		t.Fatalf("%v: %s", err, written)
	}
	return held
}

// Each copy of a job is all of it, so what one says that the one before said
// is not said again; an attempt that is over is said once, whichever copy says
// it first, and what the next attempt does is said anew.
func TestNarrationSaysEachThingOnce(t *testing.T) {
	const params = `{"resourceId":"res-1","motivation":"highlighting"}`
	analyzing := strings.Replace(jobHeld, `"progress":{}`, `"progress":{"percentage":10,"message":{"code":"analyzing"}}`, 1)
	further := strings.Replace(analyzing, `"percentage":10`, `"percentage":60`, 1)
	second := func(held string) string { return strings.Replace(held, `"attempt":1`, `"attempt":2`, 1) }
	const failed = `,"lastAttempt":{"attempt":1,"holder":"did:web:example.org:agents:w","endedAt":"2026-10-26T00:00:01Z","error":"overloaded","failureClass":"transient"}`
	const back = `,"lastAttempt":{"attempt":2,"holder":"did:web:example.org:agents:w","endedAt":"2026-10-26T00:00:01Z"}`
	var said narration
	for _, c := range []struct {
		name, status, more string
		want               []string
	}{
		{"it waits", "pending", ``, nil},
		{"taken", "running", jobHeld + jobHeard, nil},
		{"its first progress", "running", analyzing + jobHeard, []string{"Analyzing text"}},
		{"further, doing the same", "running", further + jobHeard, nil},
		{"the attempt failed", "pending", failed, []string{"Attempt 1 failed (overloaded); the job is to be done again"}},
		{"taken again", "running", second(jobHeld) + jobHeard + failed, nil},
		{"the same work, in another attempt", "running", second(analyzing) + jobHeard + failed, []string{"Analyzing text"}},
		{"given back", "pending", back, []string{"Attempt 2 was given back; the job is to be done again"}},
		{"done", "complete", strings.Replace(further, `"code":"analyzing"`, `"code":"complete-created","count":3,"motivation":"highlighting"`, 1) + jobEnded + `,"made":{"annotations":3}`, []string{"Created 3 highlights"}},
	} {
		standing, err := standingOf(jobOf(t, jobJSON("mark", params, c.status, 1, c.more)))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := said.news(standing)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: said %q (%v), want %q", c.name, got, err, c.want)
		}
	}
}

// A job's end is what its holder said of the work and what the record has of
// it, each as the type it is, and either may be missing.
func TestAJobsEndIsReadAsWhatItIs(t *testing.T) {
	made := api.ResourceMade{ResourceId: resourceIdOf(t, "res-new"), ResourceName: "Derived"}
	for _, c := range []struct {
		name, more   string
		result, made any
	}{
		{"both", `,"result":{"truncated":true,"citations":2,"citationsDropped":1},"made":{"resourceId":"res-new","resourceName":"Derived"}`, api.YieldJobDone{Truncated: true, Citations: 2, CitationsDropped: 1}, made},
		{"nothing said of it", `,"made":{"resourceId":"res-new","resourceName":"Derived"}`, nil, made},
		{"a decline, with nothing made", `,"result":{"declined":true,"reason":"empty"}`, api.JobDeclined{Declined: true, Reason: "empty"}, nil},
		{"neither", ``, nil, nil},
	} {
		done := jobOf(t, jobJSON("yield", yieldParams, "complete", 1, jobHeld+jobEnded+c.more)).(api.JobComplete)
		result, made, err := jobEnd(done)
		if err != nil || !reflect.DeepEqual(result, c.result) || !reflect.DeepEqual(made, c.made) {
			t.Errorf("%s: read as %#v and %#v (%v), want %#v and %#v", c.name, result, made, err, c.result, c.made)
		}
	}
}

// resourceIdOf is a test's id, made as every id is: through the kind's rule.
func resourceIdOf(t *testing.T, text string) api.ResourceId {
	t.Helper()
	id, err := api.ParseResourceId(text)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The nouns are the launcher's; the motivations are the spec's. Every
// motivation has a noun and no noun is for a motivation that is none.
func TestEveryMotivationHasItsNoun(t *testing.T) {
	motivations := readSpecSchema(t, "Motivation.json").Enum
	if len(motivations) == 0 {
		t.Fatal("the spec's motivations could not be read")
	}
	stated := map[api.Motivation]bool{}
	for _, motivation := range motivations {
		stated[api.Motivation(motivation)] = true
		if markNouns[api.Motivation(motivation)] == "" {
			t.Errorf("the motivation %q has no noun", motivation)
		}
	}
	for motivation, noun := range markNouns {
		if !stated[motivation] {
			t.Errorf("the noun %q is for %q, which is no motivation", noun, motivation)
		}
	}
}

// What the terminal says a completed mark job did, for each motivation: the
// words its last progress line says, each with its singular.
func TestMarkedTextSaysWhatAMarkJobDid(t *testing.T) {
	one, issue := 1, map[string]int{"rule": 4, "issue": 2}
	for _, c := range []struct {
		motivation api.Motivation
		made       int
		result     api.MarkJobDone
		want       string
	}{
		{"highlighting", 3, api.MarkJobDone{Found: 4}, "created 3 highlights (4 found)"},
		{"commenting", 2, api.MarkJobDone{Found: 2}, "created 2 comments (2 found)"},
		{"assessing", 1, api.MarkJobDone{Found: 1}, "created 1 assessment (1 found)"},
		{"linking", 4, api.MarkJobDone{Found: 5, Errors: &one}, "created 4 references (5 found, 1 error)"},
		{"tagging", 6, api.MarkJobDone{Found: 6, ByCategory: &issue}, "created 6 tags (6 found): issue 2, rule 4"},
	} {
		if got := markedText(c.motivation, api.AnnotationsMade{Annotations: c.made}) + foundText(c.result); got != c.want {
			t.Errorf("%s: %q, want %q", c.motivation, got, c.want)
		}
		// The last line counts what the job's last progress message counted,
		// in the words that message is given.
		var created api.JobProgressMessage
		if err := created.From(api.JobProgressCompleteCreated{Count: c.made, Motivation: c.motivation}); err != nil {
			t.Fatalf("%s: not a progress message: %v", c.motivation, err)
		}
		progress := progressText(&created)
		if lower := strings.ToLower(progress[:1]) + progress[1:]; !strings.HasPrefix(c.want, lower+" (") {
			t.Errorf("%s: the progress line says %q and the last line %q", c.motivation, progress, c.want)
		}
	}
}

// requiredOfTheCaller: the parameters a yield job requires, but for those the
// command states itself.
func requiredOfTheCaller(t *testing.T) []string {
	t.Helper()
	required := slices.DeleteFunc(readSpecSchema(t, "GenerationJobRequest.json").Required, func(param string) bool { return yieldJobStates[param] != nil })
	if len(required) == 0 {
		t.Fatal("a yield job requires nothing of its caller: this test would pass for the wrong reason")
	}
	return required
}

// The flag table is the launcher's; the parameters are the spec's. Every flag
// gives a parameter a yield job is asked with, of a type the flag reads, and
// every parameter the job requires of its caller has a flag: one the spec
// comes to require fails here until it has one, or the command states it.
func TestEveryYieldJobFlagGivesAParameter(t *testing.T) {
	request := readSpecSchema(t, "GenerationJobRequest.json")
	if len(request.Properties) == 0 {
		t.Fatal("the spec's GenerationJobRequest could not be read: this test would pass for the wrong reason")
	}
	for name, flag := range yieldJobFlags {
		property, named := request.Properties[flag.param]
		if !named {
			t.Errorf("%s gives %q, which a yield job is not asked with", name, flag.param)
			continue
		}
		if property.Type != "string" || flag.kind != flagText {
			t.Errorf("%s reads a text for %q, which is a %s", name, flag.param, property.Type)
		}
	}
	for _, param := range requiredOfTheCaller(t) {
		if yieldJobFlags.flagOf(param) == "" {
			t.Errorf("a yield job requires %q, and no flag gives it", param)
		}
	}
	for param := range yieldJobStates {
		if _, named := request.Properties[param]; !named {
			t.Errorf("the command states %q, which a yield job is not asked with", param)
		}
		if flag := yieldJobFlags.flagOf(param); flag != "" {
			t.Errorf("the command states %q, and %s gives it", param, flag)
		}
	}
}

// What a yield job requires of its caller is refused before anything is
// gathered, naming the flag: the caller has not yet paid for a gather.
func TestYieldDelegateRefusesAMissingParameterBeforeGathering(t *testing.T) {
	required := requiredOfTheCaller(t)
	for _, missing := range required {
		args := []string{"--delegate", "res-1"}
		for _, param := range required {
			if param != missing {
				args = append(args, yieldJobFlags.flagOf(param), "given")
			}
		}
		// An empty value gives nothing.
		for _, args := range [][]string{args, append(append([]string{}, args...), yieldJobFlags.flagOf(missing), "")} {
			fake, restore := withFake(t)
			out, errOut := harness.CaptureOutput(t, func() {
				if code := Yield(args); code == 0 {
					t.Errorf("%v: must refuse", args)
				}
			})
			harness.MustContainAll(t, "refusal", out+errOut, "--delegate needs "+yieldJobFlags.flagOf(missing))
			if len(fake.RequestLog()) != 0 {
				t.Errorf("%v: refused, and still asked for %v", args, ops(fake))
			}
			restore()
		}
	}
}

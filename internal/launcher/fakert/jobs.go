package main

// jobs.go — the dispatcher of fakert's bus, and the one worker there: a job
// that is asked for is taken and done at once. The dispatcher announces a job
// whole after each change of it, so what a client hears is one api.Job after
// another, each with a higher revision.

import (
	"encoding/json"
	"maps"
	"os"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
)

const (
	fakeAgents    = "did:web:example.github.io:test-kb:agents:"
	fakeJobAsker  = "did:web:example.github.io:test-kb:users:fake"
	fakeJobHolder = fakeAgents + "xynolog-worker-local"
	fakeJobTime   = "2026-01-01T00:00:00.000Z"
)

// fakeMarkEnds: what a `mark` job of each motivation came to: how many
// annotations the record has of it, and what its worker said of the work.
var fakeMarkEnds = map[api.Motivation]struct {
	made int
	said api.MarkJobDone
}{
	api.MotivationHighlighting: {3, api.MarkJobDone{Found: 4}},
	api.MotivationCommenting:   {2, api.MarkJobDone{Found: 2}},
	api.MotivationAssessing:    {1, api.MarkJobDone{Found: 1}},
	api.MotivationLinking:      {4, api.MarkJobDone{Found: 5, Errors: fakeCount(1)}},
	api.MotivationTagging:      {6, api.MarkJobDone{Found: 6, ByCategory: &map[string]int{"rule": 4, "issue": 2}}},
}

func fakeCount(n int) *int { return &n }

// fakeJobOf: the job a job:create asks for, as the queue has it: it waits. Its
// type and its resource are the request's. A yield job names no resource (its
// context's focus does), so the fake's stands in; and the context itself is
// its holder's alone.
func fakeJobOf(asked map[string]any) map[string]any {
	description, _ := asked["job"].(map[string]any)
	given, _ := description["params"].(map[string]any)
	params := map[string]any{"resourceId": "res-src"}
	maps.Copy(params, given)
	delete(params, "context")
	if resource, named := description["resourceId"]; named {
		params["resourceId"] = resource
	}
	return map[string]any{
		"status": "pending",
		"params": params,
		"metadata": map[string]any{
			"id": "fake-job-1", "type": description["jobType"], "userId": fakeJobAsker,
			"created": fakeJobTime, "revision": 1, "retryCount": 0, "maxRetries": 1,
		},
	}
}

// fakeJobGivenBack: the job whose attempt settled, a job:settle, gives back, as
// the queue then has it: it waits again.
func fakeJobGivenBack(settled map[string]any) map[string]any {
	job := fakeJobOf(map[string]any{"job": map[string]any{
		"jobType": api.JobTypeMark, "params": map[string]any{"motivation": api.MotivationHighlighting},
	}})
	job["metadata"].(map[string]any)["id"] = settled["jobId"]
	job["lastAttempt"] = map[string]any{"attempt": settled["attempt"], "holder": fakeJobHolder, "endedAt": fakeJobTime}
	return job
}

// fakeJobID: the id of a job, "" for what is none.
func fakeJobID(job map[string]any) string {
	metadata, _ := job["metadata"].(map[string]any)
	id, _ := metadata["id"].(string)
	return id
}

// doFakeJob: job, which waits, is taken and done, and announced at each change.
//
// FAKERT_JOB_RETRY=<message>: the first attempt fails, and the job waits again
// and is taken again.
//
// FAKERT_JOB_FAIL=<message>: the job fails.
//
// FAKERT_JOB_RESULT=<json>: what its worker says of the work, in place of the
// fake's own. A DECLINE is one: a job that ran fine, with nothing made.
func doFakeJob(job map[string]any) {
	id := fakeJobID(job)
	metadata, _ := job["metadata"].(map[string]any)
	params, _ := job["params"].(map[string]any)
	revision := metadata["revision"]
	// stands: the job is announced as standing so, one revision on.
	stands := func(status string, more map[string]any) {
		switch n := revision.(type) {
		case int:
			revision = n + 1
		case float64: // as encoding/json reads one
			revision = n + 1
		}
		now := maps.Clone(metadata)
		now["revision"] = revision
		copied := map[string]any{"status": status, "metadata": now, "params": params}
		maps.Copy(copied, more)
		busPublish(string(bus.JobAnnounce.Channel()), "", "", map[string]any{"jobId": id, "job": copied})
	}

	attempt, last := 1, map[string]any(nil)
	held := func(progress map[string]any) map[string]any {
		return map[string]any{"attempt": attempt, "holder": fakeJobHolder, "startedAt": fakeJobTime, "progress": progress}
	}
	working := func(progress map[string]any) {
		more := held(progress)
		more["heardAt"] = fakeJobTime
		if last != nil {
			more["lastAttempt"] = last
		}
		stands("running", more)
	}

	mark := metadata["type"] == string(api.JobTypeMark)
	code := "generating-resource"
	if mark {
		code = "analyzing"
	}
	begun := map[string]any{"percentage": 10, "message": map[string]any{"code": code}}
	working(map[string]any{})
	working(begun)
	if why := os.Getenv("FAKERT_JOB_RETRY"); why != "" {
		last = map[string]any{"attempt": attempt, "holder": fakeJobHolder, "endedAt": fakeJobTime, "error": why, "failureClass": "transient"}
		metadata["retryCount"] = 1
		stands("pending", map[string]any{"lastAttempt": last})
		attempt = 2
		working(map[string]any{})
		working(begun)
	}

	motivation, _ := params["motivation"].(string)
	ends, known := fakeMarkEnds[api.Motivation(motivation)]
	ended := func(status string, progress, made, more map[string]any) {
		copied := held(progress)
		copied["completedAt"] = fakeJobTime
		if made != nil {
			copied["made"] = made
		}
		maps.Copy(copied, more)
		stands(status, copied)
	}
	// Of a mark job the record has a count at any end; of another, what it made.
	var nothing map[string]any
	if mark {
		nothing = map[string]any{"annotations": 0}
	}
	failed := func(why string) { ended("failed", begun, nothing, map[string]any{"error": why}) }
	if why := os.Getenv("FAKERT_JOB_FAIL"); why != "" {
		failed(why)
		return
	}
	if mark && !known {
		failed("fakert does no mark job of this motivation")
		return
	}
	if scripted := os.Getenv("FAKERT_JOB_RESULT"); scripted != "" {
		var said any
		if err := json.Unmarshal([]byte(scripted), &said); err != nil {
			failed("fakert: FAKERT_JOB_RESULT is not JSON: " + err.Error())
			return
		}
		ended("complete", begun, nothing, map[string]any{"result": said})
		return
	}
	if mark {
		created := map[string]any{"percentage": 100, "message": map[string]any{"code": "complete-created", "count": ends.made, "motivation": motivation}}
		working(created)
		ended("complete", created, map[string]any{"annotations": ends.made}, map[string]any{"result": ends.said})
		return
	}
	ended("complete", map[string]any{"percentage": 100, "message": map[string]any{"code": "complete-generated", "truncated": false}},
		map[string]any{"resourceId": "res-new", "resourceName": "Generated"},
		map[string]any{"result": api.YieldJobDone{}})
}

package verbs

// mcp_jobs.go — a delegated job, as `xynoros mcp` answers it. A delegating
// tool (mark_delegate, yield_generate) waits for its job, sending its
// progress as notifications when the client asked for them, and cancels the
// job when the call is cancelled. job_status reads one later; jobAnswer is
// how a job's status becomes an answer, the one mapping that job_status and,
// once the MCP library carries the Tasks extension, tasks/get both give
// (LAUNCHER-MCP §Delegated jobs as MCP Tasks).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynoros/cli/internal/launcher"
)

// jobCancelWithin is how long a cancelled call waits for the queue to take
// its job's cancellation.
const jobCancelWithin = 10 * time.Second

// followDelegation follows job until it completes, and gives its completion.
// A job that fails, or one whose call is cancelled, is the tool's error, with
// what was made for it before; a cancelled call cancels its job, which the
// queue does cooperatively: a running job stops when its holder does. A call
// cancelled while its job is being asked for goes on until the job is named,
// or is not in the time a request has, since only a named job can be stopped.
func followDelegation(ctx context.Context, call mcpCall, job *xynolog.Delegation) (api.JobComplete, error) {
	var done api.JobComplete
	if err := ctx.Err(); err != nil {
		return done, err
	}
	c := call.client()
	following, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(c.Context(), stop)()
	// Whichever of the two comes last, the call's cancelling or the job's
	// naming, ends the following.
	var named atomic.Bool
	defer context.AfterFunc(ctx, func() {
		if named.Load() {
			stop()
		}
	})()
	notify := progressNotifier(ctx, call)
	var jobID api.JobId
	var told narration
	var standing jobStanding
	for copied, err := range job.Events(following) {
		if err != nil {
			var ended *xynolog.JobError
			switch {
			case ctx.Err() != nil && !jobID.IsZero():
				return done, cancelJob(ctx, c, jobID, call.instrument())
			case errors.As(err, &ended) && ended.Code == api.JobErrorCodeCancelled:
				return done, endRefusal(standing, "Job %s was cancelled.", ended.JobID)
			case errors.As(err, &ended):
				return done, endRefusal(standing, "Job %s failed: %s", ended.JobID, ended.Message)
			case jobID.IsZero() && mayBeAsked(err) != "":
				return done, &mcpRefusal{mcpFailure(call, err) + "\n" + mayBeAsked(err)}
			}
			return done, err
		}
		held, unread := copied.Member()
		if unread != nil {
			return done, unread
		}
		if standing, unread = standingOf(held); unread != nil {
			return done, unread
		}
		if jobID.IsZero() {
			jobID = standing.metadata.Id
			named.Store(true)
			if ctx.Err() != nil {
				return done, cancelJob(ctx, c, jobID, call.instrument())
			}
			notify(fmt.Sprintf("Job %s created", jobID))
		}
		news, unread := told.news(standing)
		for _, line := range news {
			notify(line)
		}
		if unread != nil {
			return done, fmt.Errorf("how job %s stands cannot be read: %w", jobID, unread)
		}
		if complete, is := held.(api.JobComplete); is {
			return complete, nil
		}
	}
	// Events ends with neither an end nor a failure once the call is
	// cancelled.
	if ctx.Err() != nil && !jobID.IsZero() {
		return done, cancelJob(ctx, c, jobID, call.instrument())
	}
	return done, fmt.Errorf("job %s was no longer followed before it completed", jobID)
}

// endRefusal is the tool's error for a job that ended without being done: how
// it ended, and, on a line of its own, what was made for it before.
func endRefusal(job jobStanding, format string, a ...any) error {
	said := fmt.Sprintf(format, a...)
	made, err := job.hadMade()
	if err != nil {
		return fmt.Errorf("%s: what was made for it cannot be read: %w", said, err)
	}
	if made != "" {
		said += "\n" + made
	}
	return &mcpRefusal{said}
}

// cancelJob cancels the job of a call that was cancelled, and says so as the
// call's error.
func cancelJob(ctx context.Context, c *launcher.VerbClient, jobID api.JobId, instrument *[]api.Instrument) error {
	asked, cancelled := context.WithTimeout(context.WithoutCancel(ctx), jobCancelWithin)
	defer cancelled()
	reply, err := c.Job.Cancel(asked, jobID, instrument)
	if err != nil {
		return &mcpRefusal{fmt.Sprintf("The call was cancelled; cancelling its job %s failed: %v", jobID, err)}
	}
	held, err := reply.Job.Member()
	if err != nil {
		return unknownState(jobID, err)
	}
	standing, err := standingOf(held)
	if err != nil {
		return unknownState(jobID, err)
	}
	if !reply.Accepted {
		return endRefusal(standing, "The call was cancelled; its job %s was over already.", jobID)
	}
	return endRefusal(standing, "The call was cancelled, and its job %s was asked to stop.", jobID)
}

// progressNotifier sends a call's progress as notifications, when the
// client gave the call a progress token, and does nothing otherwise; ctx is
// the call's, which ties each notification to its request. Each
// notification is one step further on: a job states no total.
func progressNotifier(ctx context.Context, call mcpCall) func(said string) {
	token := call.request.Params.GetProgressToken()
	if token == nil {
		return func(string) {}
	}
	steps := 0.0
	return func(said string) {
		steps++
		err := call.request.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: token, Message: said, Progress: steps})
		if err != nil {
			fmt.Fprintf(os.Stderr, "xynoros mcp: a progress notification was not sent: %v\n", err)
		}
	}
}

// callersJob is the job jobID as the queue holds it, one of api.Job's
// members, when the person signed in to the call's knowledge base asked for
// it. A job that is another person's, or that the queue no longer keeps, is
// unknown: a server answering a job id it was not given reveals nothing
// about it.
func callersJob(ctx context.Context, call mcpCall, jobID api.JobId) (any, error) {
	job, err := call.client().Job.Status(ctx, jobID)
	var failed *xynolog.BusRequestError
	if errors.As(err, &failed) && failed.Code == api.BusRequestErrorCodeNotFound {
		return nil, unknownJob(jobID)
	}
	if err != nil {
		return nil, err
	}
	held, err := job.Member()
	if err != nil {
		return nil, unknownState(jobID, err)
	}
	standing, err := standingOf(held)
	if err != nil {
		return nil, unknownState(jobID, err)
	}
	signee, err := call.session.Signee(ctx)
	if err != nil {
		return nil, err
	}
	if signee.Did != standing.metadata.UserId {
		return nil, unknownJob(jobID)
	}
	return held, nil
}

func unknownState(jobID api.JobId, err error) error {
	return fmt.Errorf("job %s is in a state this launcher does not know: %w", jobID, err)
}

func unknownJob(jobID api.JobId) error {
	return &mcpRefusal{fmt.Sprintf("No job %s is known to this knowledge base.", jobID)}
}

// jobAnswer is a job, one of api.Job's members, as a tool answers it:
// working, with its last progress; completed, with what was made for it and
// its holder's result; or cancelled, with what was made for it before.
// A job that failed is the tool's error, with its holder's words and what was
// made for it before: a job's failure is the tool's, not the protocol's.
func jobAnswer(jobID api.JobId, held any) (mcpAnswer, error) {
	answer := map[string]any{"jobId": jobID}
	switch job := held.(type) {
	case api.JobPending:
		answer["status"] = "working"
	case api.JobRunning:
		answer["status"] = "working"
		said, err := jobStanding{progress: &job.Progress}.doing()
		if err != nil {
			return mcpAnswer{}, fmt.Errorf("job %s's progress cannot be read: %w", jobID, err)
		}
		if said != "" {
			answer["statusMessage"] = said
		}
	case api.JobComplete:
		answer["status"] = "completed"
		if job.Result != nil {
			answer["result"] = job.Result
		}
		if job.Made != nil {
			answer["made"] = job.Made
		}
	case api.JobCancelled:
		answer["status"] = "cancelled"
		if job.Made != nil {
			answer["made"] = job.Made
		}
	case api.JobFailed:
		return mcpAnswer{}, endRefusal(jobStanding{made: job.Made}, "Job %s failed: %s", jobID, job.Error)
	default:
		return mcpAnswer{}, unknownState(jobID, fmt.Errorf("%T", held))
	}
	return mcpAnswer{structured: answer}, nil
}

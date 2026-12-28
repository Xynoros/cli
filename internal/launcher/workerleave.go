package launcher

// workerleave.go — a worker leaving a knowledge base, switched off there or
// removed. Its process has stopped, and its account is about to be locked. In
// between, its account says that it runs no worker there any more, and gives
// back each job it still holds: a job is its holder's alone to end, and no
// clock takes one back, so nobody could once the account is locked.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"os"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
)

// leave has the worker name leave the knowledge base kb, whose gateway answers
// at gateway, and says what came of it. One that cannot say so leaves all the
// same: switching a worker off is a promise that it reads nothing more there.
func leave(u *UI, name string, key workerKey, kb servedKB, gateway string) {
	released, err := giveBack(gateway, kb.Identity, key.signer)
	if err != nil {
		u.Warn("%s could not say at %s that it is leaving: %v", kb.Identity.ClientId, kb.Domain, err)
		fmt.Fprintf(os.Stderr, "    A job it still holds there stays with it until the worker %s is on there again.\n", name)
		return
	}
	gave := ""
	switch {
	case released == 1:
		gave = ", and gave back 1 job"
	case released > 1:
		gave = fmt.Sprintf(", and gave back %d jobs", released)
	}
	u.Log("%s runs no worker at %s any more%s", kb.Identity.ClientId, kb.Domain, gave)
}

// giveBack says at gateway, signed in as account by its key, that it runs no
// worker, and releases each attempt its workers still hold (JOBS.md §
// job:register-workers). How many it released.
func giveBack(gateway string, account api.WorkerKnowledgeBaseConfigIdentity, key *rsa.PrivateKey) (int, error) {
	ctx, web, timing := context.Background(), &http.Client{Transport: launcherTransport}, xynolog.DefaultTransportTiming()
	agent, err := xynolog.SignInAgent(ctx, xynolog.AgentConfig{
		Gateway: gateway,
		Service: xynolog.NewServiceToken(
			xynolog.KeyCredential{Issuer: account.Issuer, ClientID: account.ClientId, PrivateKey: key},
			xynolog.Issuer{HTTP: web, Timing: timing}),
		HTTP:   web,
		Timing: timing,
	})
	if err != nil {
		return 0, err
	}
	defer agent.Close()
	transport := xynolog.NewHTTPTransport(xynolog.HTTPTransportConfig{
		BaseURL:   gateway,
		Token:     agent.Token(),
		Refresher: agent,
		Channels:  bus.ReplyChannelsFor(bus.JobRegisterWorkers.Request().Channel(), bus.JobSettle.Request().Channel()),
		HTTP:      web,
		Timing:    timing,
	})
	defer transport.Close()
	wire := xynolog.NewWire(transport, xynolog.DefaultClientTiming())

	none := api.JobRegisterWorkersCommand{Client: rand.Text(), Number: 1, Workers: []api.JobWorker{}}
	answer, err := xynolog.Request(ctx, wire, bus.JobRegisterWorkers, none)
	if err != nil {
		return 0, err
	}
	released := 0
	var refused []error
	for _, held := range answer.Response.Held {
		var end api.JobSettleCommand
		err := end.From(api.ReleasedJobSettleCommand{JobId: held.JobId, Attempt: held.Attempt})
		if err == nil {
			// One that is not accepted is over already, which is all this is for.
			_, err = xynolog.Request(ctx, wire, bus.JobSettle, end)
		}
		if err != nil {
			refused = append(refused, fmt.Errorf("giving back the job %s: %w", held.JobId, err))
			continue
		}
		released++
	}
	return released, errors.Join(refused...)
}

// leaveAll has the worker name, about to be removed, leave each knowledge base
// it serves whose gateway can answer: one here while its stack runs, and one
// somebody else runs.
func leaveAll(u *UI, ss *StackSet, name string, serving servingWorker) bool {
	key, ok := keptWorkerKey(u, name)
	if !ok || key.signer == nil {
		return ok
	}
	for _, kb := range serving.Local {
		did, err := xynolog.KbDid(kb.Domain)
		if err != nil {
			u.Fail("%s: %v", kb.Domain, err)
			return false
		}
		if gateway, runs := runningGateway(ss, rootKey(did, "")); runs {
			leave(u, name, key, kb, gateway)
		}
	}
	for _, kb := range serving.Elsewhere {
		leave(u, name, key, kb, kb.GatewayUrl)
	}
	return true
}

// runningGateway: where the gateway of the stack recorded for the root of key
// answers this machine, and whether one is recorded.
func runningGateway(ss *StackSet, key string) (string, bool) {
	st := localStack(ss, key)
	if st == nil {
		return "", false
	}
	base, err := GatewayBase(st)
	return base, err == nil
}

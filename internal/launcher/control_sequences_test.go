package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/xynolog/sdk/go/api"
)

// sequenceCase: what the client and the operations do, a step at a time, each
// with what is seen of it, in no order.
type sequenceCase struct {
	Why   string `json:"why"`
	Steps []struct {
		Does sequenceStep      `json:"does"`
		Seen []json.RawMessage `json:"seen"`
	} `json:"steps"`
}

type sequenceStep struct {
	What      string `json:"what"`
	Line      string `json:"line"`
	Operation int    `json:"operation"`
}

// standIn: an operation that does what a sequence says next.
type standIn struct {
	req  *controlRequest
	does chan string
}

func (o *standIn) run(req *controlRequest, u *UI) (any, *controlFailure) {
	for does := range o.does {
		switch does {
		case "tell":
			u.Log("a line")
		case "give-up-turn":
			req.endTurn()
		}
	}
	return resultOfMethod(req.method.Name), nil
}

// sequence: a server of stand-in operations, and what is seen of it.
type sequence struct {
	t        *testing.T
	client   *io.PipeWriter
	protocol *lockedBuffer
	exited   chan int
	begins   chan *standIn
	// taken: the id of each request the server took, in the order it took
	// them. operations: the operation of each that has begun.
	taken      []string
	operations map[int]*standIn
	// read: how many of the lines the server wrote have been looked at.
	read int
}

func startSequence(t *testing.T) *sequence {
	q := &sequence{t: t, exited: make(chan int, 1), begins: make(chan *standIn, 100), operations: map[int]*standIn{}}
	s, protocol := codecServer(t, standIns(func(req *controlRequest, u *UI) (any, *controlFailure) {
		operation := &standIn{req: req, does: make(chan string)}
		q.begins <- operation
		return operation.run(req, u)
	}))
	in, client := io.Pipe()
	q.client, q.protocol = client, protocol
	go func() { q.exited <- s.serve(context.Background(), in) }()
	return q
}

// do takes a step, and returns once nothing more comes of it.
func (q *sequence) do(step sequenceStep) {
	q.t.Helper()
	switch step.What {
	case "line":
		if _, err := io.WriteString(q.client, step.Line+"\n"); err != nil {
			q.t.Fatal(err)
		}
	case "close":
		q.client.Close()
	case "tell", "give-up-turn", "finish":
		operation := q.operations[step.Operation]
		if operation == nil {
			q.t.Fatalf("the operation %d has not begun, so it cannot %s", step.Operation, step.What)
		}
		if step.What == "finish" {
			close(operation.does)
		} else {
			operation.does <- step.What
		}
	default:
		q.t.Fatalf("a step is %q, which this test cannot do", step.What)
	}
	synctest.Wait()
}

// seen: what came of step, each as a case states it.
func (q *sequence) seen(step sequenceStep) []string {
	q.t.Helper()
	lines := q.protocol.lines()[q.read:]
	q.read += len(lines)
	var seen []any
	refused := false
	for _, line := range lines {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				RequestID json.RawMessage `json:"requestId"`
			} `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code api.ControlRpcCode `json:"code"`
				Data map[string]any     `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			q.t.Fatalf("the launcher wrote a line that is not JSON: %s", line)
		}
		switch {
		case message.Method != "":
			seen = append(seen, map[string]any{"what": "told", "id": message.Params.RequestID})
		case message.Error != nil:
			refused = refused || string(message.ID) == "null"
			failure := map[string]any{"code": message.Error.Code}
			if message.Error.Data != nil {
				failure["data"] = message.Error.Data
			}
			seen = append(seen, map[string]any{"what": "error", "answer": map[string]any{"id": message.ID, "error": failure}})
		default:
			seen = append(seen, map[string]any{"what": "result", "answer": map[string]any{"id": message.ID, "result": true}})
		}
	}
	if id := requestIn(step.Line); id != "" && !refused {
		q.taken = append(q.taken, id)
	}
	for len(q.begins) > 0 {
		operation := <-q.begins
		n := q.requestOf(operation)
		if q.operations[n] != nil {
			q.t.Fatalf("the operation %d began twice", n)
		}
		q.operations[n] = operation
		seen = append(seen, map[string]any{"what": "begins", "operation": n})
	}
	if len(q.exited) > 0 {
		<-q.exited
		seen = append(seen, map[string]any{"what": "exits"})
	}
	all := make([]string, len(seen))
	for i, one := range seen {
		all[i] = canonicalJSON(q.t, one)
	}
	slices.Sort(all)
	return all
}

// requestIn: the id of the request that line is, or none.
func requestIn(line string) string {
	var message struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal([]byte(line), &message) != nil {
		return ""
	}
	return string(message.ID)
}

// requestOf: which request operation is of, counted from 0 as the server took
// them: the last it took under its id, for one before that is answered, and
// had begun or never will.
func (q *sequence) requestOf(operation *standIn) int {
	q.t.Helper()
	id, err := operation.req.id.MarshalJSON()
	if err != nil {
		q.t.Fatal(err)
	}
	for n := len(q.taken) - 1; n >= 0; n-- {
		if q.taken[n] == string(id) {
			return n
		}
	}
	q.t.Fatalf("an operation began for %s, which is no request's id", id)
	return 0
}

// end lets every operation end, and the server with them.
func (q *sequence) end() {
	q.client.Close()
	for _, operation := range q.operations {
		select {
		case <-operation.does:
		default:
			close(operation.does)
		}
	}
	synctest.Wait()
}

func canonicalJSON(t *testing.T, v any) string {
	t.Helper()
	text, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(text, &value); err != nil {
		t.Fatal(err)
	}
	if text, err = json.Marshal(value); err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// Each case of protocol/specs/src/control/sequence-cases.json and of
// lean-sequence-cases.json: a server that is sent its lines, and whose
// operations do what it says they do, shows at each step what it says is seen,
// and nothing else.
func TestControlSequences(t *testing.T) {
	for _, name := range []string{"sequence-cases.json", "lean-sequence-cases.json"} {
		var table struct {
			Cases []sequenceCase `json:"cases"`
		}
		readControlSpec(t, name, &table)
		if len(table.Cases) == 0 {
			t.Fatalf("%s has no cases", name)
		}
		for _, c := range table.Cases {
			t.Run(name+"/"+c.Why, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					q := startSequence(t)
					defer q.end()
					for i, step := range c.Steps {
						q.do(step.Does)
						want := make([]string, len(step.Seen))
						for j, one := range step.Seen {
							want[j] = canonicalJSON(t, one)
						}
						slices.Sort(want)
						if got := q.seen(step.Does); !slices.Equal(got, want) {
							t.Fatalf("step %d, %+v\nshows %s\nwant  %s", i, step.Does, fmt.Sprint(got), fmt.Sprint(want))
						}
					}
				})
			})
		}
	}
}

// A request that is cancelled before its operation begins never runs, though
// its turn has come too by the time it looks. No sequence can bring the two
// about at once.
func TestAControlRequestCancelledAsItsTurnComesNeverRuns(t *testing.T) {
	for range 100 {
		ran := false
		s, protocol := codecServer(t, standIns(func(req *controlRequest, _ *UI) (any, *controlFailure) {
			ran = true
			return resultOfMethod(req.method.Name), nil
		}))
		method, _ := controlMethodNamed("workers.list")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var id api.RequestId
		if err := json.Unmarshal([]byte(`1`), &id); err != nil {
			t.Fatal(err)
		}
		s.running.Add(1)
		s.run(&controlRequest{id: id, key: "n:1", method: method, ctx: ctx, cancel: cancel, server: s, turn: s.turns.take()})
		if lines := protocol.lines(); ran || len(lines) != 1 {
			t.Fatalf("its operation ran: %v; it was answered %v", ran, lines)
		}
		if next := s.turns.take(); !isReady(next) {
			t.Fatal("its turn did not go to the next")
		}
	}
}

func isReady(tn *turn) bool {
	select {
	case <-tn.ready:
		return true
	default:
		return false
	}
}

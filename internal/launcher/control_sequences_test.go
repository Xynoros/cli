package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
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

func startSequence(ctx context.Context, t *testing.T) *sequence {
	q := &sequence{t: t, exited: make(chan int, 1), begins: make(chan *standIn, 100), operations: map[int]*standIn{}}
	s, protocol := codecServer(t, standIns(func(req *controlRequest, u *UI) (any, *controlFailure) {
		operation := &standIn{req: req, does: make(chan string)}
		q.begins <- operation
		return operation.run(req, u)
	}))
	in, client := io.Pipe()
	q.client, q.protocol = client, protocol
	go func() { q.exited <- s.serve(ctx, in) }()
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
		case message.Method == "notifications/progress":
			seen = append(seen, map[string]any{"what": "told", "id": message.Params.RequestID})
		case message.Error != nil:
			refused = refused || string(message.ID) == "null"
			failure := map[string]any{"code": message.Error.Code}
			if message.Error.Data != nil {
				failure["data"] = message.Error.Data
			}
			seen = append(seen, map[string]any{"what": "error", "answer": map[string]any{"id": message.ID, "error": failure}})
		case message.Result != nil && string(message.Result) != "null":
			seen = append(seen, map[string]any{"what": "result", "answer": map[string]any{"id": message.ID, "result": true}})
		default:
			q.t.Fatalf("the launcher wrote a line that is neither an answer nor what its operation told: %s", line)
		}
		if message.Method == "" && message.ID == nil {
			q.t.Fatalf("the launcher wrote an answer that states no id: %s", line)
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
		if status := <-q.exited; status != 0 {
			q.t.Fatalf("the launcher exits with status %d", status)
		}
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
					q := startSequence(t.Context(), t)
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

// waiting: a request for an exclusive method, in the line for its turn.
func waiting(t *testing.T, s *controlServer) *controlRequest {
	t.Helper()
	method, _ := controlMethodNamed("workers.list")
	ctx, cancel := context.WithCancel(context.Background())
	var id api.RequestId
	if err := json.Unmarshal([]byte(`1`), &id); err != nil {
		t.Fatal(err)
	}
	s.running.Add(1)
	return &controlRequest{id: id, key: "n:1", method: method, ctx: ctx, cancel: cancel, server: s, turn: s.turns.take()}
}

// neverRan fails t unless s answered its one request that it was cancelled and
// never runs, and gave its turn to the next.
func neverRan(t *testing.T, s *controlServer, protocol *lockedBuffer) {
	t.Helper()
	lines := protocol.lines()
	if len(lines) != 1 {
		t.Fatalf("it was answered %v", lines)
	}
	var answer controlAnswer
	if err := json.Unmarshal([]byte(lines[0]), &answer); err != nil {
		t.Fatal(err)
	}
	if e := answer.Error; e == nil || e.Data == nil || e.Data.Code != api.ControlErrorCodeCancelled || e.Data.MayStillRun == nil || *e.Data.MayStillRun {
		t.Fatalf("it was answered %s, want that it was cancelled, and never runs", lines[0])
	}
	if next := s.turns.take(); !isReady(next) {
		t.Fatal("its turn did not go to the next")
	}
}

// A request that is cancelled before its operation begins never runs, though
// its turn has come too by the time it looks. No sequence can bring the two
// about at once.
func TestAControlRequestCancelledAsItsTurnComesNeverRuns(t *testing.T) {
	for range 100 {
		s, protocol := codecServer(t, standIns(func(*controlRequest, *UI) (any, *controlFailure) {
			t.Error("its operation ran")
			return nil, nil
		}))
		req := waiting(t, s)
		req.cancel()
		s.run(req)
		s.finish()
		neverRan(t, s, protocol)
	}
}

// Once the server cancels what is in flight, nothing begins: not a request
// whose turn comes before the server has got to it.
func TestAControlRequestWhoseTurnComesAsTheServerEndsNeverRuns(t *testing.T) {
	s, protocol := codecServer(t, standIns(func(*controlRequest, *UI) (any, *controlFailure) {
		t.Error("its operation ran")
		return nil, nil
	}))
	before := s.turns.take()
	req := waiting(t, s)
	s.mu.Lock()
	go s.run(req)
	s.turns.abandon(before)
	// Time enough for it to see that its turn has come.
	for range 10_000 {
		runtime.Gosched()
	}
	req.cancel()
	s.mu.Unlock()
	s.finish()
	neverRan(t, s, protocol)
}

func isReady(tn *turn) bool {
	select {
	case <-tn.ready:
		return true
	default:
		return false
	}
}

// asks: the line of a request of method, whose params are its apiVersion.
func asks(id int, method string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"apiVersion":%q}}`, id, method, api.ApiVersionControlXynologOrgV1alpha1)
}

// However a server is ended, it cancels what is in flight, waits for what runs
// to end, and exits: with status 1 where its stdin could not be read, else 0.
func TestAControlServerIsEnded(t *testing.T) {
	for how, c := range map[string]struct {
		end    func(signal context.CancelFunc, client *io.PipeWriter)
		status int
	}{
		"stdin ends":           {func(_ context.CancelFunc, client *io.PipeWriter) { client.Close() }, 0},
		"a signal comes":       {func(signal context.CancelFunc, _ *io.PipeWriter) { signal() }, 0},
		"stdin cannot be read": {func(_ context.CancelFunc, client *io.PipeWriter) { client.CloseWithError(io.ErrClosedPipe) }, 1},
	} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, signal := context.WithCancel(t.Context())
				q := startSequence(ctx, t)
				defer q.end()
				ask := sequenceStep{What: "line", Line: asks(1, "workers.list")}
				q.do(ask)
				q.seen(ask)
				c.end(signal, q.client)
				synctest.Wait()
				if lines := q.protocol.lines(); len(lines) != 1 || !strings.Contains(lines[0], `"mayStillRun":true`) || len(q.exited) != 0 {
					t.Fatalf("it wrote %v, and exited: %v; want its request cancelled, and what runs waited for", lines, len(q.exited) != 0)
				}
				close(q.operations[0].does)
				if status := <-q.exited; status != c.status {
					t.Fatalf("it exits with status %d, want %d", status, c.status)
				}
			})
		})
	}
}

// A client that reads nothing of what the server writes is still heard: it can
// cancel, ask, and end the server. All it was told is there, in order, once it
// reads.
func TestAControlClientThatReadsNothingIsHeard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began, ended := 0, 0
		s, _ := codecServer(t, standIns(func(req *controlRequest, u *UI) (any, *controlFailure) {
			began++
			u.Log("a line")
			<-req.ctx.Done()
			ended++
			return nil, nil
		}))
		unread, protocol := io.Pipe()
		s.protocol = protocol
		in, client := io.Pipe()
		exited := make(chan int, 1)
		go func() {
			exited <- s.serve(t.Context(), in)
			protocol.Close()
		}()
		for _, step := range []struct {
			line         string
			began, ended int
		}{
			{asks(1, "workers.list"), 1, 0},
			{asks(2, "workers.list"), 1, 0},
			{`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`, 2, 1},
			{asks(2, "workers.list"), 2, 1},
		} {
			fmt.Fprintln(client, step.line)
			synctest.Wait()
			if began != step.began || ended != step.ended {
				t.Fatalf("after %s: %d operations began, and %d ended; want %d and %d", step.line, began, ended, step.began, step.ended)
			}
		}
		client.Close()
		synctest.Wait()
		if ended != 2 || len(exited) != 0 {
			t.Fatalf("%d operations ended, want 2; it exited with its client untold: %v", ended, len(exited) != 0)
		}
		text, err := io.ReadAll(unread)
		if err != nil {
			t.Fatal(err)
		}
		var said []string
		for line := range strings.Lines(string(text)) {
			var message struct {
				ID     json.RawMessage `json:"id"`
				Params struct {
					RequestID json.RawMessage `json:"requestId"`
				} `json:"params"`
			}
			if err := json.Unmarshal([]byte(line), &message); err != nil {
				t.Fatal(err)
			}
			if message.ID == nil {
				said = append(said, "told of "+string(message.Params.RequestID))
			} else {
				said = append(said, "answered "+string(message.ID))
			}
		}
		if want := []string{"told of 1", "answered 1", "told of 2", "answered null", "answered 2"}; !slices.Equal(said, want) {
			t.Fatalf("it was %q, want %q", said, want)
		}
		if status := <-exited; status != 0 {
			t.Fatalf("it exits with status %d", status)
		}
	})
}

// What an operation prints is carried before its turn ends, though its last
// line has no end.
func TestAControlOperationsUnfinishedLineIsCarried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		var said []string
		printed := &printedOutput{drained: map[string]chan struct{}{}, streams: []io.Writer{w}}
		go printed.carry(r, func(line string) { said = append(said, line) })
		fmt.Fprint(w, "a line\n\nShare the cache? ")
		printed.drain()
		fmt.Fprintln(w, "the next turn's")
		printed.drain()
		if want := []string{"a line", "", "Share the cache? ", "the next turn's"}; !slices.Equal(said, want) {
			t.Fatalf("%q was carried, want %q", said, want)
		}
	})
}

// A client that is gone doesn't end what runs: the server cancels it, waits for
// it to end, and exits with status 0.
func TestAControlClientThatIsGoneEndsNothing(t *testing.T) {
	server := exec.Command(os.Args[0], "-test.run=^TestAControlServerHelper$", "--", controlServerHelper)
	stdin, err := server.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(stdin, asks(1, "workers.list"))
	told, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.Contains(told, "notifications/progress") {
		t.Fatalf("its operation told %q, %v", told, err)
	}
	stdout.Close()
	stdin.Close()
	if err := server.Wait(); err != nil {
		t.Fatalf("the server ended with %v", err)
	}
}

const controlServerHelper = "control-server"

// TestAControlServerHelper is re-executed as a control server whose operations
// end once they are cancelled.
func TestAControlServerHelper(t *testing.T) {
	if !slices.Equal(flag.Args(), []string{controlServerHelper}) {
		return
	}
	os.Exit(serveStdio(standIns(func(req *controlRequest, u *UI) (any, *controlFailure) {
		u.Log("a line")
		<-req.ctx.Done()
		return nil, nil
	})))
}

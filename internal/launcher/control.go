package launcher

// control.go — `xynoros control`: the launcher's control API, for Desktop.
//
// JSON-RPC 2.0, one message per line, requests on stdin and answers on
// stdout (protocol/contract/LAUNCHER-CONTROL.md). Every method is one of the
// launcher's commands, run by the same code the command runs, with the
// request's UI saying its lines as the request's progress. The methods, their
// schemas and the notifications are protocol/specs/src/control's: their types
// are the SDK's api package's, their rows its control package's, and their
// schemas' text its schematexts package's.
//
// stdout is the protocol's alone: the process's os.Stdout and os.Stderr are
// pipes while it serves, and what an operation prints to either is its
// request's output progress, or, between requests, a diagnostic on the real
// stderr. stdin is the protocol's too: an operation that would ask a person
// reads end of file (os.Stdin is the null device), and takes what the command
// line takes when nobody answers.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/control"
)

const controlUsage = `Usage: xynoros control

Serve the launcher's control API on stdin and stdout: JSON-RPC 2.0, one
message per line. It is for a program, Desktop, that drives the launcher the
way a person drives its commands; protocol/contract/LAUNCHER-CONTROL.md is its
contract. It serves until stdin ends, then cancels every request in flight,
waits for what they had begun to end, and exits.
`

// Control implements `xynoros control`.
func Control(args []string) int {
	for _, a := range args {
		switch a {
		case "--help", "-h":
			fmt.Print(controlUsage)
			return 0
		default:
			NewUI(false).Fail("Unknown argument: %s", a)
			return 1
		}
	}
	return serveStdio(controlHandlers)
}

// serveStdio serves operations to the client on this process's stdin and
// stdout.
func serveStdio(operations map[string]controlHandler) int {
	schemas, err := compileControlSchemas()
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ The control API's schemas do not compile: %v\n", err)
		return 1
	}
	home, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ cannot read the directory the control server is started in: %v\n", err)
		return 1
	}
	printed := &printedOutput{drained: map[string]chan struct{}{}}
	s := newControlServer(os.Stdout, os.Stderr, schemas, home, operations, printed.drain)
	if err := printed.capture(s.printed); err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		return 1
	}
	in := os.Stdin
	null, err := os.Open(os.DevNull)
	if err != nil {
		fmt.Fprintf(os.Stderr, "✗ %v\n", err)
		return 1
	}
	os.Stdin = null
	// With SIGPIPE taken, a write to a client that is gone fails, and what runs
	// goes on to its end. Else it would end the process.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return s.serve(ctx, in)
}

// controlServer serves one client.
type controlServer struct {
	protocol io.Writer // the real stdout
	diag     io.Writer // the real stderr
	schemas  *controlSchemas
	turns    turnstile
	// home: the directory the server was started in, where a request that
	// names no target is resolved. A start enters its root; each turn ends
	// back here.
	home string
	// operations: what each method does.
	operations map[string]controlHandler
	// drain waits until everything printed before it has been carried.
	drain func()

	// mu: what the client is told and what is in flight change together, so
	// that no line about a request follows its answer, and its id is free once
	// it is answered. Nothing is written while mu is held: a client that reads
	// nothing can still cancel, and stop the server.
	mu       sync.Mutex
	inFlight map[string]*controlRequest
	current  *controlRequest // the exclusive request whose turn it is, which owns what is printed
	unsent   []*controlLine  // what the client is told, from the line being written on
	running  sync.WaitGroup
	writing  sync.WaitGroup
}

// controlLine: a message to the client, a line of its own.
type controlLine struct {
	text    []byte
	written chan struct{}
}

// controlRequest: one request in flight.
type controlRequest struct {
	id     api.RequestId
	key    string
	method control.MethodRow
	params json.RawMessage
	ctx    context.Context
	cancel context.CancelFunc
	turn   *turn
	server *controlServer
	// answered: guarded by server.mu.
	answered bool
}

func newControlServer(protocol, diag io.Writer, schemas *controlSchemas, home string, operations map[string]controlHandler, drain func()) *controlServer {
	return &controlServer{protocol: protocol, diag: diag, schemas: schemas, home: home, operations: operations, drain: drain,
		inFlight: map[string]*controlRequest{}}
}

// printed takes a line an operation printed: the request whose turn it is gets
// it as output progress; between requests it is a diagnostic.
func (s *controlServer) printed(line string) {
	s.mu.Lock()
	current := s.current
	s.mu.Unlock()
	if current != nil {
		current.progress("output", line)
	} else {
		fmt.Fprintln(s.diag, scrubSecrets(line))
	}
}

// printedOutput carries what operations print to os.Stdout and os.Stderr.
type printedOutput struct {
	// drained: what the readers signal when they read a turn's end marker, by
	// marker.
	mu      sync.Mutex
	drained map[string]chan struct{}
	marks   int
	// streams: what operations print to.
	streams []io.Writer
}

// capture makes the process's os.Stdout and os.Stderr pipes, and gives said
// each line that is printed to either.
func (p *printedOutput) capture(said func(string)) error {
	for _, std := range []**os.File{&os.Stdout, &os.Stderr} {
		r, w, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("cannot capture what operations print: %v", err)
		}
		*std = w
		p.streams = append(p.streams, w)
		go p.carry(r, said)
	}
	return nil
}

func (p *printedOutput) carry(r io.Reader, said func(string)) {
	lines := bufio.NewReader(r)
	for {
		line, err := lines.ReadString('\n')
		// What was printed last may have ended no line.
		line, mark, marked := strings.Cut(strings.TrimRight(line, "\r\n"), controlTurnMark)
		if line != "" || !marked && err == nil {
			said(line)
		}
		if marked {
			p.mu.Lock()
			if done := p.drained[mark]; done != nil {
				close(done)
				delete(p.drained, mark)
			}
			p.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// controlTurnMark begins what marks the end of a turn's output in each
// captured stream.
const controlTurnMark = "\x00xynolog-control-turn "

// drain waits until everything printed before it has been carried: a mark
// written to each captured stream comes out after all of it.
func (p *printedOutput) drain() {
	var waits []chan struct{}
	for _, w := range p.streams {
		p.mu.Lock()
		p.marks++
		mark := strconv.Itoa(p.marks)
		done := make(chan struct{})
		p.drained[mark] = done
		p.mu.Unlock()
		fmt.Fprintln(w, controlTurnMark+mark)
		waits = append(waits, done)
	}
	for _, done := range waits {
		<-done
	}
}

// serve reads requests until in ends or ctx is done, then cancels each request
// in flight, and finishes.
func (s *controlServer) serve(ctx context.Context, in io.Reader) int {
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				lines <- line
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				readErr <- err
				return
			}
		}
	}()
	code := 0
loop:
	for {
		select {
		case line := <-lines:
			s.receive(line)
		case err := <-readErr:
			if err != nil {
				fmt.Fprintf(s.diag, "✗ reading the control stream: %v\n", err)
				code = 1
			}
			break loop
		case <-ctx.Done():
			break loop
		}
	}
	s.mu.Lock()
	for _, req := range s.inFlight {
		req.cancel()
	}
	s.mu.Unlock()
	s.finish()
	return code
}

// finish waits for every operation to end, and for the client to be told all
// there is to tell.
func (s *controlServer) finish() {
	s.running.Wait()
	s.writing.Wait()
}

// rpcMessage: a JSON-RPC message as it is read. A member JSON-RPC does not
// define makes the message invalid.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// receive reads one line: a request, which it answers or hands to a handler,
// or a notification from the client.
func (s *controlServer) receive(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if trimmed[0] == '[' {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "this API takes no batches: send each request on its own line"})
		return
	}
	var msg rpcMessage
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&msg); err != nil {
		var unknown *json.UnmarshalTypeError
		if errors.As(err, &unknown) || strings.HasPrefix(err.Error(), "json: unknown field") {
			s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "not a JSON-RPC request: " + err.Error()})
			return
		}
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeParseError, Message: "not JSON: " + err.Error()})
		return
	}
	if decoder.More() {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeParseError, Message: "more than one JSON value on a line"})
		return
	}
	if msg.JSONRPC != "2.0" || msg.Method == nil || *msg.Method == "" {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: `a request states "jsonrpc": "2.0" and a method`})
		return
	}
	if msg.ID == nil {
		s.notified(*msg.Method, msg.Params)
		return
	}
	if fault := s.schemas.check(requestIDSchema, msg.ID); fault != nil {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "a request's id: " + fault.message})
		return
	}
	key, ok := requestKey(msg.ID)
	if !ok {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "a request's id is written with no fraction and no exponent"})
		return
	}
	s.mu.Lock()
	_, busy := s.inFlight[key]
	s.mu.Unlock()
	if busy {
		s.reply(nil, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "a request with the id " + string(msg.ID) + " is in flight"})
		return
	}
	method, known := controlMethodNamed(*msg.Method)
	if !known {
		s.reply(msg.ID, &rpcError{Code: api.ControlRpcCodeMethodNotFound, Message: fmt.Sprintf("no method %q: see protocol/specs/src/control/methods.json", *msg.Method)})
		return
	}
	if failure := s.schemas.checkParams(method, msg.Params); failure != nil {
		s.reply(msg.ID, failure.rpc())
		return
	}
	var id api.RequestId
	if err := json.Unmarshal(msg.ID, &id); err != nil {
		s.reply(msg.ID, &rpcError{Code: api.ControlRpcCodeInvalidRequest, Message: "a request's id could not be read: " + err.Error()})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := &controlRequest{id: id, key: key, method: method, params: msg.Params, ctx: ctx, cancel: cancel, server: s}
	s.mu.Lock()
	s.inFlight[key] = req
	s.mu.Unlock()
	if method.Exclusive {
		req.turn = s.turns.take()
	}
	s.running.Add(1)
	go s.run(req)
}

// requestKey: an id as this server tells ids apart, and whether it is one: a
// string, or an integer written as one. JSON-RPC allows null and fractions;
// this API does not, so an id always names one request, and is sent back as
// its client wrote it.
func requestKey(id json.RawMessage) (string, bool) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(id))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", false
	}
	switch value := value.(type) {
	case string:
		return "s:" + value, true
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return "n:" + strconv.FormatInt(n, 10), true
		}
	}
	return "", false
}

func controlMethodNamed(name string) (control.MethodRow, bool) {
	for _, m := range control.Methods {
		if m.Name == name {
			return m, true
		}
	}
	return control.MethodRow{}, false
}

// notified handles a notification from the client: a cancellation. Any other
// is no notification of this API, and, as JSON-RPC has it, unanswered.
func (s *controlServer) notified(method string, params json.RawMessage) {
	if method != "notifications/cancelled" {
		fmt.Fprintf(s.diag, "control: ignored the notification %q, which the client does not send in this API\n", method)
		return
	}
	if failure := s.schemas.check(controlNotificationSchema(method), params); failure != nil {
		fmt.Fprintf(s.diag, "control: ignored a cancellation whose params are not Cancelled's: %s\n", failure.message)
		return
	}
	var cancelled api.Cancelled
	if err := json.Unmarshal(params, &cancelled); err != nil {
		fmt.Fprintf(s.diag, "control: ignored a cancellation: %v\n", err)
		return
	}
	id, err := cancelled.RequestId.MarshalJSON()
	if err != nil {
		fmt.Fprintf(s.diag, "control: ignored a cancellation: %v\n", err)
		return
	}
	key, ok := requestKey(id)
	if !ok {
		return
	}
	s.mu.Lock()
	req := s.inFlight[key]
	s.mu.Unlock()
	if req != nil {
		req.cancel()
	}
}

func controlNotificationSchema(name string) string {
	for _, n := range control.Notifications {
		if n.Name == name {
			return n.ParamsSchema
		}
	}
	panic("no notification " + name + " in protocol/specs/src/control/methods.json")
}

// run handles req in its turn, and answers it: with what its operation
// returns, or, cancelled first, with control.cancelled. Cancelled before its
// turn came, it never runs. An operation that cannot stop when cancelled goes
// on to its end holding its turn, and what it returns is not sent.
func (s *controlServer) run(req *controlRequest) {
	defer s.running.Done()
	if req.turn != nil {
		select {
		case <-req.turn.ready:
		case <-req.ctx.Done():
		}
		// Both may be so, and then it hasn't begun either. serve holds the
		// lock while it cancels what is in flight, so nothing begins meanwhile.
		s.mu.Lock()
		begins := req.ctx.Err() == nil
		if begins {
			s.current = req
		}
		s.mu.Unlock()
		if !begins {
			s.turns.abandon(req.turn)
			s.answer(req, nil, cancelled(false))
			return
		}
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		result, failure := req.operate()
		if req.turn != nil {
			// Its output, all of it carried, comes before its answer.
			s.drain()
		}
		// What a cancelled operation returns may be of the cancellation's
		// making.
		if req.ctx.Err() == nil {
			s.answer(req, result, failure)
		}
	}()
	select {
	case <-ended:
	case <-req.ctx.Done():
	}
	if req.ctx.Err() != nil {
		s.answer(req, nil, cancelled(true))
	}
	<-ended
	req.endTurn()
}

// endTurn ends req's turn, once everything it printed has been carried. The
// next exclusive request's turn begins.
func (req *controlRequest) endTurn() {
	if req.turn == nil {
		return
	}
	s := req.server
	if err := os.Chdir(s.home); err != nil {
		fmt.Fprintf(s.diag, "✗ control: cannot return to %s after %s: %v\n", s.home, req.method.Name, err)
	}
	s.drain()
	s.mu.Lock()
	if s.current == req {
		s.current = nil
	}
	s.mu.Unlock()
	s.turns.give(req.turn)
	req.turn = nil
}

// cancelled: what a cancelled request is answered with, once its operation has
// begun, or before.
func cancelled(begun bool) *controlFailure {
	message := "cancelled by the client: its turn had not come, and it never runs"
	if begun {
		message = "cancelled by the client: the launcher stopped waiting, and what it had begun may still run"
	}
	return &controlFailure{code: api.ControlErrorCodeCancelled, message: message, mayStillRun: &begun}
}

// answer sends req's one answer, unless it has one.
func (s *controlServer) answer(req *controlRequest, result any, failure *controlFailure) {
	response := s.responseTo(req, result, failure)
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.answered {
		return
	}
	req.answered = true
	delete(s.inFlight, req.key)
	req.cancel()
	s.say(response)
}

// responseTo: the answer to req, its result held to its schema.
func (s *controlServer) responseTo(req *controlRequest, result any, failure *controlFailure) map[string]any {
	if failure != nil {
		return s.response(req.id, nil, failure.rpc())
	}
	text, err := json.Marshal(result)
	if err == nil {
		if fault := s.schemas.check(req.method.ResultSchema, text); fault != nil {
			err = fmt.Errorf("its result does not hold to %s: %s", req.method.ResultSchema, fault.message)
		}
	}
	if err != nil {
		fmt.Fprintf(s.diag, "✗ control: %s: %v\n", req.method.Name, err)
		return s.response(req.id, nil, (&controlFailure{code: api.ControlErrorCodeFailed, message: "the launcher could not answer: " + err.Error(), rpcCode: api.ControlRpcCodeInternalError}).rpc())
	}
	return s.response(req.id, json.RawMessage(text), nil)
}

// rpcError: a JSON-RPC error object.
type rpcError struct {
	Code    api.ControlRpcCode `json:"code"`
	Message string             `json:"message"`
	Data    *api.ErrorData     `json:"data,omitempty"`
}

// reply answers a line that no request is taken of: id nil where it names
// none, or one in flight.
func (s *controlServer) reply(id json.Marshaler, failure *rpcError) {
	response := s.response(id, nil, failure)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.say(response)
}

// response: a JSON-RPC response, an error's data held to its schema.
func (s *controlServer) response(id json.Marshaler, result json.RawMessage, failure *rpcError) map[string]any {
	if id == nil {
		id = json.RawMessage("null")
	}
	response := map[string]any{"jsonrpc": "2.0", "id": id}
	if failure != nil {
		failure.Message = scrubSecrets(failure.Message)
		if failure.Data != nil {
			data, _ := json.Marshal(failure.Data)
			if fault := s.schemas.check(control.ErrorDataSchema, data); fault != nil {
				said := fmt.Sprintf("an error's data does not hold to %s: %s", control.ErrorDataSchema, fault.message)
				fmt.Fprintf(s.diag, "✗ control: %s\n", said)
				failure = (&controlFailure{code: api.ControlErrorCodeFailed, message: "the launcher could not answer: " + said, rpcCode: api.ControlRpcCodeInternalError}).rpc()
			}
		}
		response["error"] = failure
	} else {
		response["result"] = result
	}
	return response
}

// notify sends a notification about req, held to its schema first. It waits
// until it is written, or req is answered or cancelled: an operation says no
// more than its client reads.
func (s *controlServer) notify(req *controlRequest, method string, params any) {
	if !slices.Contains(req.method.Sends, method) {
		fmt.Fprintf(s.diag, "✗ control: %s sends none of %s (its row lists %s), and one is not sent\n", req.method.Name, method, strings.Join(req.method.Sends, ", "))
		return
	}
	text, err := json.Marshal(params)
	if err == nil {
		if fault := s.schemas.check(controlNotificationSchema(method), text); fault != nil {
			err = errors.New(fault.message)
		}
	}
	if err != nil {
		fmt.Fprintf(s.diag, "✗ control: a %s of %s does not hold to its schema, and is not sent: %v\n", method, req.method.Name, err)
		return
	}
	s.mu.Lock()
	if req.answered {
		s.mu.Unlock()
		return
	}
	written := s.say(map[string]any{"jsonrpc": "2.0", "method": method, "params": json.RawMessage(text)})
	s.mu.Unlock()
	select {
	case <-written:
	case <-req.ctx.Done():
	}
}

// say puts message after all that the client is told before it, and doesn't
// wait for it to be written. The caller holds s.mu.
func (s *controlServer) say(message any) (written <-chan struct{}) {
	line := &controlLine{written: make(chan struct{})}
	text, err := json.Marshal(message)
	if err != nil {
		fmt.Fprintf(s.diag, "✗ control: a message could not be written: %v\n", err)
		close(line.written)
		return line.written
	}
	line.text = append(text, '\n')
	s.unsent = append(s.unsent, line)
	if len(s.unsent) == 1 {
		s.writing.Add(1)
		go s.write()
	}
	return line.written
}

// write writes each line that is unsent, in order, until none is.
func (s *controlServer) write() {
	defer s.writing.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.unsent) > 0 {
		line := s.unsent[0]
		s.mu.Unlock()
		if _, err := s.protocol.Write(line.text); err != nil {
			fmt.Fprintf(s.diag, "✗ control: writing the control stream: %v\n", err)
		}
		close(line.written)
		s.mu.Lock()
		s.unsent = s.unsent[1:]
	}
}

// progress sends one line of req's progress, as a person would read it,
// without colour and without a secret value the launcher knows.
func (req *controlRequest) progress(kind api.ProgressKind, text string) {
	req.server.notify(req, "notifications/progress", api.Progress{RequestId: req.id, Kind: kind, Text: scrubSecrets(stripANSI(text))})
}

// ui: the UI req's operation speaks through: each line its progress, when
// its method's row lists progress, and nothing, never the terminal, when it
// lists none.
func (req *controlRequest) ui() *UI {
	said := req.progress
	if !slices.Contains(req.method.Sends, "notifications/progress") {
		said = func(api.ProgressKind, string) {}
	}
	return &UI{said: said, refused: &refusal{}}
}

// controlFailure: why an operation failed, as its error states it.
type controlFailure struct {
	code        api.ControlErrorCode
	message     string
	retryable   bool
	choices     []api.Target
	fields      []api.FieldFault
	supported   []string
	mayStillRun *bool
	rpcCode     api.ControlRpcCode // 0: api.ControlRpcCodeOperationFailed
}

func (f *controlFailure) rpc() *rpcError {
	code := f.rpcCode
	if code == 0 {
		code = api.ControlRpcCodeOperationFailed
	}
	return &rpcError{Code: code, Message: f.message, Data: &api.ErrorData{
		Code: f.code, Retryable: f.retryable, Choices: listed(f.choices), Fields: listed(f.fields),
		Supported: listed(f.supported), MayStillRun: f.mayStillRun,
	}}
}

// failed: the failure of an operation that refused through u, as its first
// refusal says it, under the code it named. A step whose refusals name no
// code (u.Fail) fails under stepCode, the code its method gives that step. An
// operation that failed without refusing at all printed why, if it said
// anything: its message says so.
func failed(u *UI, stepCode api.ControlErrorCode) *controlFailure {
	f := &controlFailure{code: u.refused.code, message: u.refused.message, choices: u.refused.choices}
	if f.code == "" {
		f.code = stepCode
	}
	if f.message == "" {
		f.message = "the operation failed without refusing: its progress is everything it printed"
	}
	f.retryable = f.code.Retryable()
	return f
}

// stripANSI removes terminal escapes (colour, bold) from a line.
func stripANSI(s string) string {
	if !strings.Contains(s, "\033[") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\033' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

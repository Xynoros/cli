package launcher

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/xynoros/cli/internal/launcher/harness"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/control"
)

// lockedBuffer: a bytes.Buffer the server's goroutines write to at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := strings.TrimSpace(l.b.String())
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// codecServer: a control server of operations whose answers go to a buffer,
// and which captures nothing that is printed.
func codecServer(t *testing.T, operations map[string]controlHandler) (*controlServer, *lockedBuffer) {
	t.Helper()
	schemas, err := compileControlSchemas()
	if err != nil {
		t.Fatalf("the control schemas do not compile: %v", err)
	}
	home, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	protocol := &lockedBuffer{}
	return newControlServer(protocol, &lockedBuffer{}, schemas, home, operations, func() {}), protocol
}

// resultOfMethod: a result that method's schema admits. The case tables are of
// what is sent around an operation, and not of what a command does.
func resultOfMethod(method string) any {
	switch method {
	case "launcher.about":
		return api.AboutResult{Development: true, ApiVersions: []string{string(api.ApiVersionControlXynologOrgV1alpha1)}, ImageRegistry: imageRegistry}
	case "identity.useradd":
		return api.IdentityUseraddResult{Email: "person@example.com", Identity: "did:web:example.com:users:1", Created: true}
	case "identity.users.list":
		return api.IdentityUsersListResult{Users: []api.IdentityUser{}}
	case "identity.workers.list", "identity.workers.revoke":
		return api.IdentityWorkersListResult{Workers: []api.IdentityWorker{}}
	case "identity.workers.grant":
		return api.IdentityWorkersGrantResult{Worker: api.IdentityWorker{Name: "alice", Identity: "did:web:example.com:agents:1", Enabled: true},
			Created: true, Did: kbDid("did:web:example.com"), Gateway: "https://example.com", ClientId: "xynolog-worker-alice"}
	case "workers.list", "workers.remove":
		return api.WorkersListResult{Workers: []api.MachineWorker{}}
	case "workers.add", "workers.give", "workers.withdraw":
		return api.MachineWorker{Name: "cloud", DefinedBy: api.MachineWorkerDefinedByMachine, KnowledgeBases: []api.WorkerKnowledgeBase{}}
	case "roots.list":
		return api.RootsListResult{Roots: []api.Root{}}
	case "stack.stop":
		return api.StackStopResult{DryRun: true}
	case "runtimes.status":
		return api.RuntimesStatusResult{Runtimes: []api.RuntimeState{}}
	case "logs.follow":
		return api.LogsFollowResult{Services: []api.ServiceRole{}}
	case "service.signal":
		return api.ServiceSignalResult{Delivered: true}
	default:
		return map[string]any{}
	}
}

// standIns: operation in place of what each method does.
func standIns(operation controlHandler) map[string]controlHandler {
	operations := map[string]controlHandler{}
	for _, m := range control.Methods {
		operations[m.Name] = operation
	}
	return operations
}

type requestCase struct {
	Name   string `json:"name"`
	Line   string `json:"line"`
	Answer *struct {
		ID     json.RawMessage `json:"id"`
		Result bool            `json:"result"`
		Error  *struct {
			Code api.ControlRpcCode `json:"code"`
			Data *struct {
				Code      api.ControlErrorCode `json:"code"`
				Retryable bool                 `json:"retryable"`
				Fields    []string             `json:"fields"`
				Supported []string             `json:"supported"`
				// MayStillRun: only a cancelled request's says it.
				MayStillRun *bool `json:"mayStillRun"`
			} `json:"data"`
		} `json:"error"`
	} `json:"answer"`
}

// Each case of protocol/specs/src/control/request-cases.json: the line, sent
// to the launcher's codec, is answered as the case says.
func TestControlRequestCases(t *testing.T) {
	text, err := os.ReadFile(harness.ProtocolSpec(t, "control", "request-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []requestCase `json:"cases"`
	}
	if err := json.Unmarshal(text, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Cases) == 0 {
		t.Fatal("request-cases.json has no cases")
	}
	for _, c := range table.Cases {
		t.Run(c.Name, func(t *testing.T) {
			s, protocol := codecServer(t, standIns(func(req *controlRequest, _ *UI) (any, *controlFailure) {
				return resultOfMethod(req.method.Name), nil
			}))
			s.receive([]byte(c.Line))
			s.running.Wait()
			lines := protocol.lines()
			if c.Answer == nil {
				if len(lines) != 0 {
					t.Fatalf("a notification was answered: %v", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("answered with %d lines, want 1: %v", len(lines), lines)
			}
			var got struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Result  json.RawMessage `json:"result"`
				Error   *rpcError       `json:"error"`
			}
			if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
				t.Fatalf("the answer is not JSON: %v", err)
			}
			if got.JSONRPC != "2.0" {
				t.Errorf("jsonrpc = %q", got.JSONRPC)
			}
			if !jsonEqual(t, got.ID, c.Answer.ID) {
				t.Errorf("id = %s, want %s", got.ID, c.Answer.ID)
			}
			if c.Answer.Result {
				if got.Error != nil || len(got.Result) == 0 {
					t.Fatalf("answered %s, want a result", lines[0])
				}
				return
			}
			want := c.Answer.Error
			if got.Error == nil {
				t.Fatalf("answered %s, want error %d", lines[0], want.Code)
			}
			if got.Error.Code != want.Code {
				t.Errorf("error code %d, want %d (%s)", got.Error.Code, want.Code, got.Error.Message)
			}
			if want.Data == nil {
				if got.Error.Data != nil {
					t.Errorf("error data %+v, want none", got.Error.Data)
				}
				return
			}
			data := got.Error.Data
			if data == nil {
				t.Fatalf("no error data, want %s", want.Data.Code)
			}
			if data.Code != want.Data.Code || data.Retryable != want.Data.Retryable {
				t.Errorf("data %s retryable %v, want %s retryable %v", data.Code, data.Retryable, want.Data.Code, want.Data.Retryable)
			}
			var fields []string
			if data.Fields != nil {
				for _, f := range *data.Fields {
					fields = append(fields, f.Field)
				}
			}
			slices.Sort(fields)
			wantFields := slices.Clone(want.Data.Fields)
			slices.Sort(wantFields)
			if !slices.Equal(fields, wantFields) {
				t.Errorf("fields %v, want %v", fields, wantFields)
			}
			var supported []string
			if data.Supported != nil {
				supported = *data.Supported
			}
			if !slices.Equal(supported, want.Data.Supported) {
				t.Errorf("supported %v, want %v", supported, want.Data.Supported)
			}
			if !reflect.DeepEqual(data.MayStillRun, want.Data.MayStillRun) {
				t.Errorf("mayStillRun %v, want %v", data.MayStillRun, want.Data.MayStillRun)
			}
		})
	}
}

// jsonEqual: whether a and b are the same JSON value.
func jsonEqual(t *testing.T, a, b json.RawMessage) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

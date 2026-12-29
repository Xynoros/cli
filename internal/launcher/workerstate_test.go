package launcher

// What the launcher keeps of this machine's workers: which knowledge bases
// each serves, as whom and where; the port each is published on; and where
// somebody switched one on or off.

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/xynolog/cli/internal/launcher/harness"
	"github.com/xynolog/cli/internal/launcher/stack"
	"github.com/xynolog/sdk/go/api"
)

// servedAt: a knowledge base on a worker's list, at gateway, signed in at as
// clientID, with one engine of model ("" for a worker of this machine's,
// whose engines are its document's).
func servedAt(domain, gateway, clientID, model string) servedKB {
	kb := servedKB{Domain: domain, GatewayUrl: gateway}
	kb.Identity.Issuer, kb.Identity.ClientId = "http://keycloak.localhost:8080/realms/"+domain, clientID
	if model != "" {
		kb.Engines = modelEngine(api.WorkerModelEngineConfig{Engine: api.Engine{Provider: "ollama", Model: model}, BaseUrl: "http://192.168.64.1:11434"})
	}
	return kb
}

// modelEngine: the one engine model, which makes resources.
func modelEngine(model api.WorkerModelEngineConfig) []api.WorkerEngineConfig {
	filter, err := jobFilter("yield.resource")
	if err != nil {
		panic(err)
	}
	model.Jobs = []api.JobFilter{filter}
	engines := make([]api.WorkerEngineConfig, 1)
	if err := engines[0].From(model); err != nil {
		panic(err)
	}
	return engines
}

func domainsOf(served []servedKB) string {
	var out []string
	for _, kb := range served {
		out = append(out, kb.Domain)
	}
	return strings.Join(out, " ")
}

// changed: the state once change is made of what is kept.
func changed(t *testing.T, change func(*workerState)) workerState {
	t.Helper()
	state, err := changeWorkerState(change)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// asKept: state as its file would hold it, to compare. An engine is the text it
// was read from, whose spacing is the file's.
func asKept(t *testing.T, state workerState) string {
	t.Helper()
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// What one command keeps, the next reads: whole, in the order of the domains,
// and to the owner alone.
func TestWhatIsKeptOfTheWorkersIsReadBack(t *testing.T) {
	harness.Home(t)
	if state, err := loadWorkerState(); err != nil || !reflect.DeepEqual(state, workerState{}) {
		t.Fatalf("before anything is kept: %+v, %v", state, err)
	}
	kept := changed(t, func(s *workerState) {
		s.serve("local", servedAt("b.example:kb", "http://b", "xynolog-worker-local", "small"))
		s.serve("local", servedAt("a.example:kb", "http://a", "xynolog-worker-local", "large"))
		s.serve("cloud", servedAt("a.example:kb", "http://a", "xynolog-worker-cloud", ""))
		s.turn("a.example:kb", "thinking", true)
		s.registered("a.example:kb", "cloud", "thumb")
	})
	read, err := loadWorkerState()
	if err != nil || asKept(t, read) != asKept(t, kept) {
		t.Fatalf("kept %s\nread %s, %v", asKept(t, kept), asKept(t, read), err)
	}
	if got := domainsOf(read.Workers["local"].Local); got != "a.example:kb b.example:kb" {
		t.Errorf("local serves %q", got)
	}
	if on, said := read.said("a.example:kb", "thinking"); !on || !said {
		t.Errorf("thinking was switched on: %v, %v", on, said)
	}
	if on, said := read.said("b.example:kb", "thinking"); on || said {
		t.Errorf("nobody said anything of thinking there: %v, %v", on, said)
	}
	if got := read.KnowledgeBases["a.example:kb"].Keys["cloud"]; got != "thumb" {
		t.Errorf("the key registered there is %q", got)
	}
	if said := harness.OpenToOthers(t, workerStatePath()); said != "" {
		t.Errorf("the file is open to others: %s", said)
	}
}

// A file that holds anything but what is kept is refused, by name: read as
// empty, it would start workers that serve less than they should.
func TestWhatIsKeptOfTheWorkersIsNotGuessedAt(t *testing.T) {
	harness.Home(t)
	changed(t, func(s *workerState) { s.turn("a.example:kb", "cloud", true) })
	for _, text := range []string{"", "{", `{"workers": 3}`, `{"added": []}`} {
		if err := os.WriteFile(workerStatePath(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadWorkerState(); err == nil || !strings.Contains(err.Error(), workerStatePath()) {
			t.Errorf("%q is read, or refused without its name: %v", text, err)
		}
		if _, err := changeWorkerState(func(*workerState) {}); err == nil {
			t.Errorf("%q is written over", text)
		}
	}
}

// Two commands that change it at once both do.
func TestTwoChangesOfTheWorkersAtOnceAreBothKept(t *testing.T) {
	harness.Home(t)
	var both sync.WaitGroup
	names := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, name := range names {
		both.Add(1)
		go func() {
			defer both.Done()
			_, _ = changeWorkerState(func(s *workerState) { s.turn("a.example:kb", name, true) })
		}()
	}
	both.Wait()
	state, err := loadWorkerState()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(state.KnowledgeBases["a.example:kb"].On); got != len(names) {
		t.Errorf("%d of %d changes are kept", got, len(names))
	}
}

// A knowledge base's next start puts its own in place of what its last did,
// and only its own.
func TestAStartReplacesWhatItsLastPlaced(t *testing.T) {
	var s workerState
	s.serve("local", servedAt("a.example:kb", "http://old", "xynolog-worker-local", "small"))
	s.serve("local", servedAt("b.example:kb", "http://b", "xynolog-worker-local", "small"))
	s.serve("cloud", servedAt("a.example:kb", "http://old", "xynolog-worker-cloud", ""))
	s.leave("a.example:kb")
	if got := domainsOf(s.Workers["local"].Local); got != "b.example:kb" {
		t.Errorf("local serves %q", got)
	}
	if _, kept := s.Workers["cloud"]; kept {
		t.Error("a worker that serves nothing is kept")
	}
	s.serve("local", servedAt("b.example:kb", "http://new", "xynolog-worker-local", "small"))
	if got := s.Workers["local"].Local; len(got) != 1 || got[0].GatewayUrl != "http://new" {
		t.Errorf("local serves %+v", got)
	}
}

// One port holds one gateway: a start that takes it takes off every worker the
// other knowledge bases whose gateway was there, and says each once.
func TestAStartDisplacesWhoeverWasOnItsGatewaysPort(t *testing.T) {
	var s workerState
	for _, name := range []string{"local", "cloud"} {
		s.serve(name, servedAt("a.example:kb", "http://192.168.64.1:14000", "xynolog-worker-"+name, "m"))
		s.serve(name, servedAt("b.example:kb", "http://192.168.64.1:14001", "xynolog-worker-"+name, "m"))
	}
	if got := s.displace("c.example:kb", 14000); !reflect.DeepEqual(got, []string{"a.example:kb"}) {
		t.Errorf("displaced %v", got)
	}
	if got := domainsOf(s.Workers["cloud"].Local); got != "b.example:kb" {
		t.Errorf("cloud serves %q", got)
	}
	if got := s.displace("b.example:kb", 14001); got != nil {
		t.Errorf("a start displaces itself: %v", got)
	}
}

// The first worker is where the one worker was; each other has a port no
// knowledge base's block uses and no other worker has, and keeps it.
func TestEachWorkerKeepsAPortOfItsOwn(t *testing.T) {
	var s workerState
	fiat := map[int]bool{}
	for _, d := range serviceDescriptors {
		for _, need := range d.ports {
			for block := range 100 {
				fiat[blockPort(need.port, block)] = true
			}
		}
	}
	if got := s.port(localWorker); got != 24100 {
		t.Errorf("local is on %d", got)
	}
	ports := map[int]string{24100: localWorker}
	for i := range 30 {
		name := "w" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		s.serve(name, servedAt("a.example:kb", "http://a", "id", "m"))
		p := s.port(name)
		if other, taken := ports[p]; taken {
			t.Errorf("%s and %s are both on %d", name, other, p)
		}
		if fiat[p] {
			t.Errorf("%s is on %d, which a knowledge base's block places", name, p)
		}
		ports[p] = name
	}
	if s.leave("a.example:kb"); len(s.Workers) != 0 {
		t.Errorf("%d workers are kept that serve nothing", len(s.Workers))
	}
	s.serve("again", servedAt("a.example:kb", "http://a", "id", "m"))
	if got := s.port("again"); got != 24106 {
		t.Errorf("with every port free again, a worker is on %d", got)
	}
}

// A knowledge base somebody else runs is served beside the local ones, by the
// worker it was added to, in place of what that worker had of its domain.
func TestAKnowledgeBaseElsewhereIsOneWorkers(t *testing.T) {
	var s workerState
	s.serve("cloud", servedAt("a.example:kb", "http://a", "xynolog-worker-cloud", ""))
	if replaced := s.add("cloud", servedAt("far.example:kb", "https://far", "xynolog-worker-alice", "")); replaced {
		t.Error("the first is said to replace one")
	}
	if replaced := s.add("cloud", servedAt("far.example:kb", "https://far.new", "xynolog-worker-alice", "")); !replaced {
		t.Error("the second is not said to replace the first")
	}
	if got := s.Workers["cloud"]; domainsOf(got.Local) != "a.example:kb" || domainsOf(got.Elsewhere) != "far.example:kb" || got.Elsewhere[0].GatewayUrl != "https://far.new" {
		t.Errorf("cloud serves %+v", got)
	}
	s.leave("a.example:kb")
	if _, kept := s.Workers["cloud"]; !kept {
		t.Error("a worker that serves a knowledge base elsewhere is forgotten")
	}
	if !s.drop("cloud", "far.example:kb") || s.drop("cloud", "far.example:kb") {
		t.Error("what was added comes off once")
	}
}

// An entry is what the worker's document says of a knowledge base but for its
// engines, member for member: a member the schema gains is one that is kept,
// or the entry the launcher writes would lack it.
func TestAKeptKnowledgeBaseIsAWorkersEntryButItsEngines(t *testing.T) {
	kept, entry := reflect.TypeFor[servedKB](), reflect.TypeFor[api.WorkerKnowledgeBaseConfig]()
	if kept.NumField() != entry.NumField() {
		t.Fatalf("%d members are kept of an entry's %d", kept.NumField(), entry.NumField())
	}
	for i := range entry.NumField() {
		want := entry.Field(i)
		got, ok := kept.FieldByName(want.Name)
		if !ok || got.Type != want.Type || jsonName(got) != jsonName(want) {
			t.Errorf("an entry's %s is kept as %v", want.Name, got)
		}
	}
}

// entryNotTaken: what a launcher kept of a local knowledge base that did not
// say what a `yield` job yields, which no worker takes.
func entryNotTaken(domain, gateway string) string {
	return `{"domain":"` + domain + `","gatewayUrl":"` + gateway + `","identity":{"issuer":"http://keycloak.localhost:8080/realms/xynolog","clientId":"xynolog-worker-local"},` +
		`"engines":[{"engine":{"provider":"ollama","model":"gemma3:1b"},"jobs":[{"jobType":"yield"}],"baseUrl":"http://192.168.64.1:11434"}]}`
}

// keepRaw: what is kept of the workers, as its file holds it.
func keepRaw(t *testing.T, text string) {
	t.Helper()
	if err := writeOwnerOnly(workerStatePath(), []byte(text)); err != nil {
		t.Fatal(err)
	}
}

// oneOutdated: `local` and thinking each with an entry of old.example:local
// that it does not take, `local` with one of kept.example:local that it does,
// and cloud, whose engines this machine's document gives, with old.example's.
func oneOutdated(t *testing.T) {
	t.Helper()
	text := func(kb servedKB) string {
		b, err := json.Marshal(kb)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	old := entryNotTaken("old.example:local", "http://192.168.64.1:14001")
	keepRaw(t, `{"workers":{`+
		`"local":{"port":24100,"local":[`+old+`,`+text(servedAt("kept.example:local", "http://192.168.64.1:14002", "xynolog-worker-local", "m"))+`],"elsewhere":null},`+
		`"thinking":{"port":24106,"local":[`+old+`],"elsewhere":null},`+
		`"cloud":{"port":24107,"local":[`+text(servedAt("old.example:local", "http://192.168.64.1:14001", "xynolog-worker-cloud", ""))+`],"elsewhere":null}},`+
		`"knowledgeBases":null}`)
}

// A worker refuses its document whole for one entry it does not take, and then
// serves nobody. So an entry another launcher wrote, in a form this one's
// workers do not take, is left out and named, and every other is served.
func TestAnEntryAWorkerWouldRefuseStopsNoOtherKnowledgeBase(t *testing.T) {
	harness.Home(t)
	oneOutdated(t)
	state := keptState(t)
	if want := []outdatedKB{{"local", "old.example:local"}, {"thinking", "old.example:local"}}; !slices.Equal(state.outdated, want) {
		t.Errorf("outdated: %v, want %v", state.outdated, want)
	}
	if got := domainsOf(state.Workers["local"].Local); got != "kept.example:local" {
		t.Errorf("local serves %q, want what it takes", got)
	}
	if _, serves := state.Workers["thinking"]; serves {
		t.Error("thinking has nothing it takes, and is kept as serving")
	}
	if got := domainsOf(state.Workers["cloud"].Local); got != "old.example:local" {
		t.Errorf("cloud serves %q: its engines are this machine's, so its entry is one it takes", got)
	}

	// What the entry lacks is what its job yields: with that stated, it is kept.
	keepRaw(t, `{"workers":{"local":{"port":24100,"local":[`+strings.Replace(entryNotTaken("old.example:local", "http://192.168.64.1:14001"),
		`{"jobType":"yield"}`, `{"jobType":"yield","params":{"yields":"resource"}}`, 1)+`],"elsewhere":null}},"knowledgeBases":null}`)
	if state := keptState(t); len(state.outdated) != 0 || !state.serves("local", "old.example:local") {
		t.Errorf("the entry with what its job yields stated is not kept: %+v", state)
	}
}

// A start says whose entries it leaves out, but for those it writes again. One
// of one worker writes that one's alone.
func TestAStartSaysWhatItDoesNotWriteAgain(t *testing.T) {
	for _, c := range []struct {
		why    string
		asked  workerAsked
		domain string
		want   []outdatedKB
	}{
		{"another knowledge base's start", workerAsked{}, "old.example:local", []outdatedKB{{"local", "old.example:local"}, {"thinking", "old.example:local"}}},
		{"its own", workerAsked{}, exampleDomain, nil},
		{"its own, of one worker", workerAsked{name: "local"}, exampleDomain, []outdatedKB{{"thinking", exampleDomain}}},
	} {
		harness.Home(t)
		oneOutdated(t)
		b, err := os.ReadFile(workerStatePath())
		if err != nil {
			t.Fatal(err)
		}
		keepRaw(t, strings.ReplaceAll(string(b), "old.example:local", c.domain))
		w, err := planned(t, poolOf(provided("cloud", "anthropic", "claude")), 14000, c.asked)
		if err != nil {
			t.Fatalf("%s: %v", c.why, err)
		}
		if !slices.Equal(w.outdated, c.want) {
			t.Errorf("%s: it says %v, want %v", c.why, w.outdated, c.want)
		}
	}
}

// What the launcher writes is what a worker takes: each entry a start writes,
// of every worker the fixture knowledge base can have, on every Inference
// document and on one that names no engine, comes back as it was put there.
func TestEveryEntryAStartWritesIsOneAWorkerTakes(t *testing.T) {
	none := fixtureStack(t, "ollama-gemma")
	none.Inference.Spec.Engines = api.ArchivistEngines{}
	for why, st := range map[string]*stack.Stack{
		"anthropic":     fixtureStack(t, "anthropic"),
		"ollama-gemma":  fixtureStack(t, "ollama-gemma"),
		"three engines": threeEngines(t),
		"no engine":     none,
	} {
		defs, err := definedWorkers(fixtureRoot, st, poolOf(provided("cloud", "anthropic", "claude")))
		if err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		for _, d := range defs {
			harness.Home(t)
			entry, err := workerEntry(placed(t, st), exampleKB.Domain, d)
			if err != nil {
				t.Fatalf("%s: %s: %v", why, d.name, err)
			}
			changed(t, func(s *workerState) { s.serve(d.name, entry) })
			got := keptState(t)
			if len(got.outdated) != 0 || !got.serves(d.name, exampleKB.Domain) {
				t.Errorf("%s: what a start wrote for %s is not an entry a worker takes: %+v", why, d.name, got)
				continue
			}
			wrote, _ := json.Marshal(entry)
			read, _ := json.Marshal(got.Workers[d.name].Local[0])
			if string(wrote) != string(read) {
				t.Errorf("%s: %s: wrote %s\nread  %s", why, d.name, wrote, read)
			}
		}
	}
}

// A command that changes what is kept keeps no entry a worker does not take,
// and says whose it was. One that only reads it says so too, and changes
// nothing.
func TestACommandSaysWhoseEntryIsOutdated(t *testing.T) {
	const said = "worker local — old.example:local goes unserved: what its last start kept for it is in a form this xynolog does not read"
	root := knownKB(t, "anthropic", true)
	oneOutdated(t)
	before, err := os.ReadFile(workerStatePath())
	if err != nil {
		t.Fatal(err)
	}
	out := mustWorker(t, "list")
	if strings.Count(out, said) != 1 {
		t.Errorf("list says it %d times, want once:\n%s", strings.Count(out, said), out)
	}
	if after, err := os.ReadFile(workerStatePath()); err != nil || string(after) != string(before) {
		t.Errorf("list changed what is kept (%v):\n%s", err, after)
	}

	out = mustWorker(t, "kb", "remove", "--worker", "local", "--root", root)
	if strings.Count(out, said) != 1 {
		t.Errorf("kb remove says it %d times, want once:\n%s", strings.Count(out, said), out)
	}
	if state := keptState(t); len(state.outdated) != 0 || !state.serves("local", "kept.example:local") {
		t.Errorf("after a change: %+v", state)
	}
}

// What is kept of a knowledge base that is forgotten, or of a worker that is
// removed, is gone, whether a worker takes it or not.
func TestWhatIsGoneIsNotSaidToBeOutdated(t *testing.T) {
	harness.Home(t)
	oneOutdated(t)
	if state := changed(t, func(s *workerState) { s.leave("old.example:local") }); len(state.outdated) != 0 {
		t.Errorf("forgotten, and said: %v", state.outdated)
	}
	oneOutdated(t)
	state := changed(t, func(s *workerState) { s.remove("thinking"); s.take("local", "old.example:local") })
	if len(state.outdated) != 0 {
		t.Errorf("removed and switched off, and said: %v", state.outdated)
	}
}

// An entry that names no knowledge base is nobody's to write again, so the file
// is refused, by name.
func TestAnEntryThatNamesNoKnowledgeBaseIsRefused(t *testing.T) {
	harness.Home(t)
	keepRaw(t, `{"workers":{"local":{"port":24100,"local":[{"engines":[]}],"elsewhere":null}},"knowledgeBases":null}`)
	if _, err := loadWorkerState(); err == nil || !strings.Contains(err.Error(), workerStatePath()) {
		t.Errorf("want a refusal naming %s, got %v", workerStatePath(), err)
	}
}

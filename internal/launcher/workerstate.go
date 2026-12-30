package launcher

// workerstate.go — what the launcher keeps of this machine's workers
// (workerdefs.go says which there are): the knowledge bases each serves, the
// port each is published on, where somebody switched one on or off, and the
// key each was last registered with. It is shared, beside the workers' keys.
//
// A local knowledge base is put on a worker's list by its own start, as that
// start places it, and one somebody else runs by `xynoros worker kb add`.
// Nothing here is secret: a worker proves itself with its key (workerkey.go),
// and an engine names the variable holding its provider's key.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/schematexts"
)

// workerStateFile: where it is kept, under sharedStateDir.
const workerStateFile = "workers.json"

type workerState struct {
	// Workers: each worker that serves a knowledge base, by name.
	Workers map[string]servingWorker `json:"workers"`
	// KnowledgeBases: each local knowledge base that has had one, by domain.
	KnowledgeBases map[string]workedKB `json:"knowledgeBases"`
	// outdated: the local knowledge bases whose entry on a worker's list is none
	// the worker takes (loadWorkerState). Such an entry is not kept again.
	outdated []outdatedKB
}

// outdatedKB: the local knowledge base at domain, whose entry on the worker's
// list is none it takes.
type outdatedKB struct{ worker, domain string }

// said: what is said of it, and what puts it right.
func (o outdatedKB) said() (said, then string) {
	return fmt.Sprintf("worker %s — %s goes unserved: what its last start kept for it is in a form this xynoros does not read", o.worker, o.domain),
		"(its next start writes it again)"
}

// servingWorker: the knowledge bases on one worker's list, each kind in the
// order of its domains, and the port its health is published on.
type servingWorker struct {
	Port      int        `json:"port"`
	Local     []servedKB `json:"local"`
	Elsewhere []servedKB `json:"elsewhere"`
}

// servedKB: a knowledge base as a worker reaches it: its entry in the worker's
// document. Engines are those its own document gives the worker; a worker of
// this machine's has none here, since its document gives them, the same at
// every knowledge base. TestAKeptKnowledgeBaseIsAWorkersEntryButItsEngines
// holds the rest to the entry.
type servedKB struct {
	Domain     string                                `json:"domain"`
	GatewayUrl string                                `json:"gatewayUrl"`
	Identity   api.WorkerKnowledgeBaseConfigIdentity `json:"identity"`
	Engines    []api.WorkerEngineConfig              `json:"engines,omitempty"`
}

// workedKB: what was said of the workers at one local knowledge base.
type workedKB struct {
	// On: each worker somebody switched on or off there, or its first start
	// switched on. One that is not here is where onUnasked says.
	On map[string]bool `json:"on"`
	// Keys: the thumbprint of the key each worker's account there was last
	// given by this machine, by which it knows the account for its own.
	Keys map[string]string `json:"keys"`
}

// errNowhereToKeepTheWorkers: there is no home, so nothing can be kept.
var errNowhereToKeepTheWorkers = errors.New("no home directory resolvable, so there is nowhere to keep which knowledge bases the workers serve")

// workerStatePath: where it is kept; "" when homeless.
func workerStatePath() string {
	d := sharedStateDir()
	if d == "" {
		return ""
	}
	return filepath.Join(d, workerStateFile)
}

// loadWorkerState: what is kept; nothing before anything was, and without a
// home, where nothing can have been. A file that cannot be read, or holds
// anything else, is refused by name.
//
// A worker refuses its document whole for one entry that is not to its schema,
// and another launcher may have written an entry to another. So each local
// entry is held to the schema here, and one that is not is outdated: the worker
// goes without its knowledge base until a start of it writes the entry again,
// and serves every other.
func loadWorkerState() (workerState, error) {
	var state workerState
	p := workerStatePath()
	if p == "" {
		return state, nil
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	// The file's shape, but for each local entry as it was written.
	var kept struct {
		workerState
		Workers map[string]struct {
			servingWorker
			Local []json.RawMessage `json:"local"`
		} `json:"workers"`
	}
	refused := func(why error) (workerState, error) {
		return workerState{}, fmt.Errorf("%s does not hold which knowledge bases the workers serve: %v", p, why)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&kept); err != nil {
		return refused(err)
	}
	state.KnowledgeBases = kept.KnowledgeBases
	if kept.Workers != nil {
		state.Workers = map[string]servingWorker{}
	}
	for _, name := range workersInOrder(kept.Workers) {
		w := kept.Workers[name].servingWorker
		for _, written := range kept.Workers[name].Local {
			var of struct {
				Domain string `json:"domain"`
			}
			if err := json.Unmarshal(written, &of); err != nil || of.Domain == "" {
				return refused(fmt.Errorf("an entry of the worker %s names no knowledge base", name))
			}
			taken, err := toWorkerEntrySchema(written)
			if err != nil {
				return workerState{}, err
			}
			if !taken {
				state.outdated = append(state.outdated, outdatedKB{worker: name, domain: of.Domain})
				continue
			}
			var kb servedKB
			if err := json.Unmarshal(written, &kb); err != nil {
				return refused(err)
			}
			w.Local = append(w.Local, kb)
		}
		state.keep(name, w)
	}
	return state, nil
}

// workerEntrySchema: the schema of a knowledge base's entry in a worker's
// document, which the worker holds each to.
var workerEntrySchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	const id = "xynolog:service-schemas"
	document, err := jsonschema.UnmarshalJSON(strings.NewReader(schematexts.ServiceSchemas))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(id, document); err != nil {
		return nil, err
	}
	return compiler.Compile(id + "#/definitions/" + reflect.TypeFor[api.WorkerKnowledgeBaseConfig]().Name())
})

// toWorkerEntrySchema: whether a worker takes the entry, as it was written. One
// with no engines of its own is offered this machine's (servedKB), which this
// launcher writes, so it is held with an engine in their place.
func toWorkerEntrySchema(written []byte) (bool, error) {
	schema, err := workerEntrySchema()
	if err != nil {
		return false, err
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(written))
	if err != nil {
		return false, err
	}
	if entry, ok := instance.(map[string]any); ok && entry["engines"] == nil {
		reader, err := readerEngine()
		if err != nil {
			return false, err
		}
		text, err := json.Marshal([]api.WorkerEngineConfig{reader})
		if err != nil {
			return false, err
		}
		if entry["engines"], err = jsonschema.UnmarshalJSON(bytes.NewReader(text)); err != nil {
			return false, err
		}
	}
	err = schema.Validate(instance)
	var refused *jsonschema.ValidationError
	if errors.As(err, &refused) {
		return false, nil
	}
	return err == nil, err
}

// keptWorkers: loadWorkerState for a command, which says why it cannot be read.
func keptWorkers(u *UI) (workerState, bool) {
	state, err := loadWorkerState()
	if err != nil {
		u.Refuse(api.ControlErrorCodeUnreadableState, "%v", err)
	}
	return state, err == nil
}

// tellOutdated says what of s no worker takes.
func (s workerState) tellOutdated(u *UI) {
	for _, o := range s.outdated {
		said, then := o.said()
		u.Warn("%s %s", said, u.Dim(then))
	}
}

// changeKeptWorkers: changeWorkerState for a command, which says what it could
// not keep, and what of it no worker takes.
func changeKeptWorkers(u *UI, what string, change func(*workerState)) bool {
	state, err := changeWorkerState(change)
	if err != nil {
		u.Fail("%s: %v", what, err)
		return false
	}
	state.tellOutdated(u)
	return true
}

// changeWorkerState makes change of what is kept, and answers what is kept
// then. It holds the file's lock from the reading to the writing, so a change
// another command makes meanwhile is not lost.
func changeWorkerState(change func(*workerState)) (workerState, error) {
	p := workerStatePath()
	if p == "" {
		return workerState{}, errNowhereToKeepTheWorkers
	}
	var state workerState
	var err error
	if lockErr := exclusively(p, func() {
		if state, err = loadWorkerState(); err != nil {
			return
		}
		change(&state)
		var b []byte
		if b, err = json.MarshalIndent(state, "", "  "); err == nil {
			err = writeOwnerOnly(p, append(b, '\n'))
		}
	}); lockErr != nil {
		return workerState{}, lockErr
	}
	return state, err
}

// said: whether the worker name was switched on at the knowledge base at
// domain, and whether anything was said of it there.
func (s *workerState) said(domain, name string) (on, said bool) {
	on, said = s.KnowledgeBases[domain].On[name]
	return on, said
}

// turn switches the worker name on or off at the knowledge base at domain.
func (s *workerState) turn(domain, name string, on bool) {
	kb := s.worked(domain)
	kb.On[name] = on
}

// registered: this machine gave the worker name's account at the knowledge
// base at domain the key of thumbprint.
func (s *workerState) registered(domain, name, thumbprint string) {
	kb := s.worked(domain)
	kb.Keys[name] = thumbprint
}

// worked: what is kept of the knowledge base at domain, made when nothing is.
func (s *workerState) worked(domain string) workedKB {
	if s.KnowledgeBases == nil {
		s.KnowledgeBases = map[string]workedKB{}
	}
	kb, kept := s.KnowledgeBases[domain]
	if !kept {
		kb = workedKB{On: map[string]bool{}, Keys: map[string]string{}}
		s.KnowledgeBases[domain] = kb
	}
	return kb
}

// serve puts the local knowledge base kb on the worker name's list, in place
// of what its domain had.
func (s *workerState) serve(name string, kb servedKB) {
	s.settled(name, kb.Domain)
	w := s.serving(name)
	w.Local, _ = withKB(w.Local, kb)
	s.Workers[name] = w
}

// add puts kb, which somebody else runs, on the worker name's list, and says
// whether it took the place of one of its domain.
func (s *workerState) add(name string, kb servedKB) (replaced bool) {
	w := s.serving(name)
	w.Elsewhere, replaced = withKB(w.Elsewhere, kb)
	s.Workers[name] = w
	return replaced
}

// drop takes the knowledge base at domain, which somebody else runs, off the
// worker name's list, and says whether it was on it.
func (s *workerState) drop(name, domain string) bool {
	w := s.Workers[name]
	kept := withoutKB(w.Elsewhere, domain)
	dropped := len(kept) < len(w.Elsewhere)
	w.Elsewhere = kept
	s.keep(name, w)
	return dropped
}

// take takes the local knowledge base at domain off the worker name's list.
func (s *workerState) take(name, domain string) {
	s.settled(name, domain)
	w := s.Workers[name]
	w.Local = withoutKB(w.Local, domain)
	s.keep(name, w)
}

// settled: what was kept of the knowledge base at domain for the worker name is
// written again, or gone, so whether the worker takes it is nothing to say.
func (s *workerState) settled(name, domain string) {
	s.outdated = slices.DeleteFunc(slices.Clone(s.outdated), func(o outdatedKB) bool { return o == outdatedKB{name, domain} })
}

// leave takes the local knowledge base at domain off every worker's list.
func (s *workerState) leave(domain string) {
	s.outdated = slices.DeleteFunc(slices.Clone(s.outdated), func(o outdatedKB) bool { return o.domain == domain })
	for name := range maps.Clone(s.Workers) {
		s.take(name, domain)
	}
}

// undefined: this machine's document says nothing of the worker name, so of
// its list only what a knowledge base's own documents give engines is left.
func (s *workerState) undefined(name string) {
	w := s.Workers[name]
	w.Local = slices.DeleteFunc(slices.Clone(w.Local), func(kb servedKB) bool { return len(kb.Engines) == 0 })
	w.Elsewhere = nil
	s.keep(name, w)
}

// serves: whether the worker name has the local knowledge base at domain on its
// list.
func (s workerState) serves(name, domain string) bool {
	return slices.ContainsFunc(s.Workers[name].Local, func(kb servedKB) bool { return kb.Domain == domain })
}

// remove: this machine has no worker name any more: it serves nothing and is
// on nowhere. Which key its accounts were given stays, by which each is known
// for this machine's, and locked, at its knowledge base's next start.
func (s *workerState) remove(name string) {
	delete(s.Workers, name)
	s.outdated = slices.DeleteFunc(slices.Clone(s.outdated), func(o outdatedKB) bool { return o.worker == name })
	for _, kb := range s.KnowledgeBases {
		delete(kb.On, name)
	}
}

// clone: the lists of s, to change and compare. What was said of each worker
// is shared with s.
func (s workerState) clone() workerState {
	s.Workers = maps.Clone(s.Workers)
	return s
}

// displace takes off every worker's list each local knowledge base but
// domain's whose gateway is on gatewayPort, and says which: one port holds one
// gateway, and a start placing its own there holds it. A worker refuses for
// good a knowledge base that answers as another.
func (s *workerState) displace(domain string, gatewayPort int) []string {
	var displaced []string
	for _, w := range s.Workers {
		for _, kb := range w.Local {
			_, port := parseHostPort(kb.GatewayUrl)
			if kb.Domain != domain && port == gatewayPort && !slices.Contains(displaced, kb.Domain) {
				displaced = append(displaced, kb.Domain)
			}
		}
	}
	slices.Sort(displaced)
	for _, other := range displaced {
		s.leave(other)
	}
	return displaced
}

// canBeHere: the workers that can run with nothing recorded of them: `local`,
// which every knowledge base has, and each that serves one.
func (s workerState) canBeHere() []string {
	names := map[string]bool{localWorker: true}
	for name := range s.Workers {
		names[name] = true
	}
	return workersInOrder(names)
}

// port: where the worker name is published. `local` is where the catalog
// places the worker; each other keeps the port it was given.
func (s *workerState) port(name string) int {
	if name == localWorker {
		return xynologDescriptor("worker").ports[0].port
	}
	return s.Workers[name].Port
}

// serving: the worker name as it is kept, or as one that serves nothing yet,
// on a port of its own.
func (s *workerState) serving(name string) servingWorker {
	if w, kept := s.Workers[name]; kept {
		return w
	}
	if s.Workers == nil {
		s.Workers = map[string]servingWorker{}
	}
	if name == localWorker {
		return servingWorker{Port: s.port(name)}
	}
	taken := map[int]bool{}
	for w := range maps.Values(s.Workers) {
		taken[w.Port] = true
	}
	for i := 0; ; i++ {
		if port := workerPort(i); !taken[port] {
			return servingWorker{Port: port}
		}
	}
}

// workerPort: the ports the workers but `local` are given, in order: 24106 to
// 24109, 24116 to 24119, and on. Within each ten a knowledge base's block
// places its services on the numbers ending 1 to 5 (portStride), and the
// shared containers are on those ending 0.
func workerPort(i int) int {
	const first, each = 24106, 4
	return first + portStride*(i/each) + i%each
}

// keep keeps w as the worker name, unless it serves nothing.
func (s *workerState) keep(name string, w servingWorker) {
	if len(w.Local) == 0 && len(w.Elsewhere) == 0 {
		delete(s.Workers, name)
		return
	}
	s.Workers[name] = w
}

func withoutKB(list []servedKB, domain string) []servedKB {
	return slices.DeleteFunc(slices.Clone(list), func(kb servedKB) bool { return kb.Domain == domain })
}

func withKB(list []servedKB, kb servedKB) (with []servedKB, replaced bool) {
	with = append(withoutKB(list, kb.Domain), kb)
	slices.SortFunc(with, func(a, b servedKB) int { return cmp.Compare(a.Domain, b.Domain) })
	return with, len(with) == len(list)
}

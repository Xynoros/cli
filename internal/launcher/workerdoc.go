package launcher

// workerdoc.go — a worker's configuration document: WorkerConfig in
// protocol/specs/, the Go SDK's type generated from it. The launcher writes one
// for each worker from the knowledge bases on its list (workerstate.go), every
// address a literal (placement), keeps it with the machine's containers'
// configs, and mounts it where the worker's image points its `--config` flag,
// so a worker neither reads a knowledge base's documents nor resolves or
// defaults anything. Secrets are never values in it: a provider's key is a
// variable the document that states the provider names (`fromEnv`), and this
// one names it.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/mediatypes"
)

// workerDocumentFile: where the document of the worker name is written.
func workerDocumentFile(name string) string { return "worker-" + name + ".json" }

// workerDocumentTarget: where the worker reads that document — the path its
// image passes to `--config`. TestConfigDocumentsAreWhereTheImagesLook holds
// the two together.
const workerDocumentTarget = "/etc/xynolog/worker.json"

// jobFilter: the filter naming one job of the engines' `jobs`, as a claim
// states it: "mark.<motivation>" is the `mark` jobs of that motivation, and
// "yield.resource" the `yield` jobs that yield a resource.
// TestEveryEngineJobHasAFilter holds it to every job the engines can give an
// engine.
func jobFilter(job string) (filter api.JobFilter, err error) {
	jobType, of, _ := strings.Cut(job, ".")
	switch {
	case jobType == string(api.MarkJobFilterJobTypeMark) && api.Motivation(of).Valid():
		var mark api.MarkJobFilter
		mark.Params.Motivation = api.Motivation(of)
		err = filter.From(mark)
	case jobType == string(api.YieldJobFilterJobTypeYield) && of == string(api.JobYieldResource):
		var yield api.YieldJobFilter
		yield.Params.Yields = api.JobYieldResource
		err = filter.From(yield)
	default:
		err = fmt.Errorf("the engines can give %q an engine, and no job filter names that job", job)
	}
	return filter, err
}

// providerAddress: where a provider's API is reached — the baseURL its entry
// in the document from states. An Ollama that states none is the machine's, at
// this start's address; an Anthropic that states none is reached where the
// launcher itself reaches Anthropic (remoteProviderAddress). Every other
// provider states one: the launcher keeps no vendor's address but Anthropic's,
// and runs no server but Ollama's. ONE decider, for the workers' engines and
// the Librarian actors'. who names the service in a refusal.
func providerAddress(p placement, from engineSource, provider api.InferenceProvider, who string) (string, error) {
	baseURL := from.providers[provider].BaseURL
	switch {
	case provider == api.InferenceProviderOllama:
		return p.ollama(baseURL), nil
	case baseURL != nil:
		return *baseURL, nil
	case provider == api.InferenceProviderAnthropic:
		return saasBase(remoteProviderAddress(from, provider)), nil
	}
	return "", planErr(from.document, from.at+"."+string(provider)+".baseURL", "is not stated: %s has no address to reach %s at", who, provider)
}

// providerKeyName: the variable holding a provider's key, as its entry in the
// document from names it; none when it names none.
func providerKeyName(from engineSource, provider api.InferenceProvider) *string {
	if key := from.providers[provider].ApiKey; key != nil {
		return &key.FromEnv
	}
	return nil
}

// modelCatalogueTarget: where the worker's image and the Librarian's each
// carry the model catalogue file, which each one's document names. A service
// reads the file only for a provider whose own API leaves a model's facts
// unsaid, and which those are is the service's to know, not the launcher's.
// TestModelCatalogueIsWhereTheImagesCarryIt holds this to the two Dockerfiles.
const modelCatalogueTarget = "/usr/share/xynolog/model-catalogue.json"

// providerKeys: the variables that kb's engines name for their providers'
// keys. The engine that reads files has no provider, and names none. Each entry
// is one the launcher wrote or held to its schema (loadWorkerState), so each
// engine in it is one of the two.
func providerKeys(kb servedKB) []string {
	var names []string
	for _, engine := range kb.Engines {
		member, err := engine.Member()
		if err != nil {
			panic(fmt.Sprintf("what a worker serves %s with: %v", kb.Domain, err))
		}
		if model, ok := member.(api.WorkerModelEngineConfig); ok && model.ApiKeyEnv != nil {
			names = append(names, *model.ApiKeyEnv)
		}
	}
	return names
}

// workerEngines: the engines the worker d does its jobs with. First its models,
// as its document states them: each is a provider and a model, at one address,
// under one key, and takes every job given it. They are in the order of the
// first job that needs each, and each one's jobs in engineJobs' order. Then,
// for the worker that reads files for their text, the engine that does, which
// needs no model.
func workerEngines(p placement, d workerDefinition) ([]api.WorkerEngineConfig, error) {
	var models []api.WorkerModelEngineConfig
	for _, j := range d.jobs {
		filter, err := jobFilter(j.job.name)
		if err != nil {
			return nil, err
		}
		model := api.WorkerModelEngineConfig{Engine: *j.engine, ApiKeyEnv: providerKeyName(d.engineSource, j.engine.Provider)}
		if model.BaseUrl, err = providerAddress(p, d.engineSource, j.engine.Provider, "the worker "+d.name); err != nil {
			return nil, err
		}
		at := slices.IndexFunc(models, func(m api.WorkerModelEngineConfig) bool { return sameEngine(m, model) })
		if at < 0 {
			at, models = len(models), append(models, model)
		}
		models[at].Jobs = append(models[at].Jobs, filter)
	}
	engines := make([]api.WorkerEngineConfig, len(models))
	for i, model := range models {
		if err := engines[i].From(model); err != nil {
			return nil, err
		}
	}
	if d.readsFiles() {
		reader, err := readerEngine()
		if err != nil {
			return nil, err
		}
		engines = append(engines, reader)
	}
	return engines, nil
}

// readerEngine: the engine that reads files for their text.
func readerEngine() (engine api.WorkerEngineConfig, err error) {
	err = engine.From(api.WorkerReaderEngineConfig{Reads: readForText()})
	return engine, err
}

// readForText: the media types whose text is read out of a file and kept
// beside it, each of which the worker reads.
func readForText() []api.DerivedTextMediaType {
	var read []api.DerivedTextMediaType
	for _, row := range mediatypes.Rows {
		if row.TextSource == mediatypes.TextSourceDerived {
			read = append(read, api.DerivedTextMediaType(row.MediaType))
		}
	}
	return read
}

// sameEngine: whether two of the worker's models are one — the same provider
// and model, at the same address, under the same key.
func sameEngine(a, b api.WorkerModelEngineConfig) bool {
	return a.Engine == b.Engine && a.BaseUrl == b.BaseUrl && reflect.DeepEqual(a.ApiKeyEnv, b.ApiKeyEnv)
}

// workerEntry: the knowledge base at kbDomain on the list of the worker d, as
// this start places it: at the gateway and the issuer it places, signed in at
// as d, and with the engines its own documents give d.
func workerEntry(p placement, kbDomain string, d workerDefinition) (servedKB, error) {
	entry := servedKB{Domain: kbDomain, GatewayUrl: p.gatewayURL()}
	entry.Identity.Issuer = p.issuer()
	entry.Identity.ClientId = workerClientID(d.name)
	if d.byMachine {
		return entry, nil
	}
	var err error
	entry.Engines, err = workerEngines(p, d)
	return entry, err
}

// workerDocument renders the document of a worker that serves serving: each
// local knowledge base, then each somebody else runs, in their order. provided
// are the engines this machine's document gives the worker, which it offers
// each knowledge base that gives it none of its own; the log level is that
// document's too.
func workerDocument(serving servingWorker, provided []api.WorkerEngineConfig, pool workerPoolDocument) ([]byte, error) {
	var doc api.WorkerConfig
	for _, kb := range slices.Concat(serving.Local, serving.Elsewhere) {
		engines := kb.Engines
		if len(engines) == 0 {
			engines = provided
		}
		doc.KnowledgeBases = append(doc.KnowledgeBases, api.WorkerKnowledgeBaseConfig{Domain: kb.Domain, GatewayUrl: kb.GatewayUrl, Identity: kb.Identity, Engines: engines})
	}
	doc.ModelCatalogue = modelCatalogueTarget
	doc.Port = xynologDescriptor("worker").ports[0].port
	doc.LogLevel = pool.spec.LogLevel
	doc.LogFormat = api.LogFormatJson
	return json.MarshalIndent(doc, "", "  ")
}

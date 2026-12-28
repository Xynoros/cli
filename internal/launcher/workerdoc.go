package launcher

// workerdoc.go — the worker's configuration document: WorkerConfig in protocol/specs/,
// the Go SDK's type generated from it. The launcher writes it for
// the one shared worker from the knowledge bases on its list
// (workerkbs.go), every address a literal (placement), keeps it with the
// machine's containers' configs, and mounts it where the worker's image points
// its `--config` flag, so the worker neither reads a knowledge base's
// documents nor resolves or defaults anything. Secrets are never values in
// it: a provider's key is a variable an Inference document names (`fromEnv`),
// and the document names it.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/mediatypes"
)

// workerDocumentFile: the worker is configured by a document, not a copy of
// the KB's. One name, staged and mounted.
const workerDocumentFile = "worker.json"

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
// in the Inference document states. An Ollama that states none is the
// machine's, at this start's address; an Anthropic that states none is
// reached where the launcher itself reaches Anthropic (remoteProviderAddress).
// Every other provider states one: the launcher keeps no vendor's address but
// Anthropic's, and runs no server but Ollama's. ONE decider, for the worker's
// engines and the Librarian actors'. who names the service in a refusal.
func providerAddress(p placement, provider api.InferenceProvider, who string) (string, error) {
	baseURL := p.st.Inference.Spec.Providers[provider].BaseURL
	switch {
	case provider == api.InferenceProviderOllama:
		return p.ollama(baseURL), nil
	case baseURL != nil:
		return *baseURL, nil
	case provider == api.InferenceProviderAnthropic:
		return saasBase(remoteProviderAddress(p.st, string(provider))), nil
	}
	return "", planErr(p.st.Files.Inference, "spec.providers."+string(provider)+".baseURL", "is not stated: %s has no address to reach %s at", who, provider)
}

// providerKeyName: the variable holding a provider's key, as its entry in the
// Inference document names it; none when it names none.
func providerKeyName(p placement, provider api.InferenceProvider) *string {
	if key := p.st.Inference.Spec.Providers[provider].ApiKey; key != nil {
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

// workerSecrets: the variables the worker's document names, and so the ones
// the worker is handed — the key of each provider an engine names: this
// start's jobs' engines, and those of every other local knowledge base on the
// list this start leaves (planWorkerServing). An added knowledge base is
// offered a local one's engines, so it names none of its own.
func workerSecrets(p placement) []string {
	var names []string
	add := func(name string) {
		if !contains(names, name) {
			names = append(names, name)
		}
	}
	for _, j := range jobEngines(p.st.Inference.Spec.Engines) {
		if name := providerKeyName(p, j.engine.Provider); name != nil {
			add(*name)
		}
	}
	for _, kb := range p.plan.Serving.others.Local {
		for _, name := range keysNamed(kb) {
			add(name)
		}
	}
	return names
}

// keysNamed: the variables that kb's engines name for their providers' keys.
// The engine that reads files has no provider, and names none. An entry is one
// the launcher wrote or held to its schema (loadWorkerList), so each engine in
// it is one of the two.
func keysNamed(kb api.WorkerKnowledgeBaseConfig) []string {
	var names []string
	for _, engine := range kb.Engines {
		member, err := engine.Member()
		if err != nil {
			panic(fmt.Sprintf("the worker's entry for %s: %v", kb.Domain, err))
		}
		if model, ok := member.(api.WorkerModelEngineConfig); ok && model.ApiKeyEnv != nil {
			names = append(names, *model.ApiKeyEnv)
		}
	}
	return names
}

// workerEngines: the engines the worker does this knowledge base's jobs with.
// First the models, projected from the engines the Inference document gives
// jobs (jobEngines): each is a provider and a model, at one address, under one
// key, and takes every job given it. They are in the order of the first job
// that needs each, and each one's jobs in engineJobs' order. Then the engine
// that reads files for their text, which needs no model, so every knowledge
// base has it, whatever its Inference document says.
func workerEngines(p placement) ([]api.WorkerEngineConfig, error) {
	var models []api.WorkerModelEngineConfig
	for _, j := range jobEngines(p.st.Inference.Spec.Engines) {
		filter, err := jobFilter(j.job.name)
		if err != nil {
			return nil, err
		}
		model := api.WorkerModelEngineConfig{Engine: *j.engine, ApiKeyEnv: providerKeyName(p, j.engine.Provider)}
		if model.BaseUrl, err = providerAddress(p, j.engine.Provider, "the worker"); err != nil {
			return nil, err
		}
		at := slices.IndexFunc(models, func(m api.WorkerModelEngineConfig) bool { return sameEngine(m, model) })
		if at < 0 {
			at, models = len(models), append(models, model)
		}
		models[at].Jobs = append(models[at].Jobs, filter)
	}
	engines := make([]api.WorkerEngineConfig, len(models)+1)
	for i, model := range models {
		if err := engines[i].From(model); err != nil {
			return nil, err
		}
	}
	if err := engines[len(models)].From(api.WorkerReaderEngineConfig{Reads: readForText()}); err != nil {
		return nil, err
	}
	return engines, nil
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

// workerEntry: the knowledge base at kbDomain's entry on the worker's list,
// as this start places it: at the gateway and the issuer it places, signed in
// at as the shared worker, and offered its engines (workerEngines).
func workerEntry(p placement, kbDomain string) (api.WorkerKnowledgeBaseConfig, error) {
	engines, err := workerEngines(p)
	if err != nil {
		return api.WorkerKnowledgeBaseConfig{}, err
	}
	entry := api.WorkerKnowledgeBaseConfig{Domain: kbDomain, GatewayUrl: p.gatewayURL(), Engines: engines}
	entry.Identity.Issuer = p.issuer()
	entry.Identity.ClientId = serviceClientID("worker")
	return entry, nil
}

// workerDocument renders the document for the shared worker from the
// entries its list serves (workerList.served), in their order, and the
// machine's worker document, whose log level it carries.
func workerDocument(entries []api.WorkerKnowledgeBaseConfig, pool workerPoolDocument) ([]byte, error) {
	var doc api.WorkerConfig
	doc.KnowledgeBases = entries
	doc.ModelCatalogue = modelCatalogueTarget
	doc.Port = xynologDescriptor("worker").ports[0].port
	doc.LogLevel = pool.spec.LogLevel
	doc.LogFormat = api.LogFormatJson
	return json.MarshalIndent(doc, "", "  ")
}

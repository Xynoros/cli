package verbs

// yield.go — `xynoros yield --upload`: register local files as KB resources
// through the SDK's yield namespace, and `--delegate`: generation from
// gathered context, which rides the JOB lifecycle rather than a single
// request/reply (see runYieldDelegate below).

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	launcher "github.com/xynoros/cli/internal/launcher"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/mediatypes"
	"github.com/xynolog/sdk/go/servicetables"
)

var yieldUsage = `Usage: xynoros yield --upload <file> [--upload <file>...] [options]

Register local files as resources in a running stack's KB. Files must live
under the KB root: the storage URI is repo-relative, and the content
belongs in the repo (commit it, and the events it adds under ` + servicetables.ArchivistLayout.Folder + `).
A file in a hidden place is refused: one whose path from the KB root has a
file or folder name that begins with ".", such as .github/page.md. So is a
file that is a resource's already, whether or not it has changed since.

Options:
  --upload <file>      File to upload (repeatable)
  --name <title>       Resource name (single --upload only; default: filename stem)
  --language <tag>     The language the files are in, as a BCP-47 tag (en, pt-BR);
                       default: the one this computer is set to
  --instrument <name>  What you do this with (repeatable; default: xynoros)
  --repo <owner/name>  Target a codespace stack
  --root <path>        Target the stack of the knowledge base at path
  --runtime <rt>       Target a stack here
  --help               Show this help

The language is recorded with each file. The one this computer is set to is, on
macOS and Windows, the first of your preferred languages, and elsewhere the one
that LC_ALL, LC_MESSAGES or LANG names. Where there is none, none is recorded,
and the command says so.

` + instrumentNote + `

Requires a session:  xynoros login
Generation from context: xynoros yield --delegate --help
`

func Yield(args []string) int {
	u := launcher.NewUI(false)
	var uploads, positional, instruments []string
	var resourceID, annotationID string
	name, repo, wantLocal := "", "", false
	rootFlag := ""
	delegate, asJSON := false, false
	// given: what the job flags gave, by the name of the parameter each gives.
	given := map[string]any{}
options:
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() (string, bool) {
			if i+1 >= len(args) {
				u.Fail("Missing value for %s", a)
				return "", false
			}
			i++
			return args[i], true
		}
		// --delegate takes its own option set; everything below stays the
		// upload path's.
		if delegate {
			if taken, ok := yieldJobFlags.take(u, a, val, given); taken {
				if !ok {
					return 1
				}
				continue
			}
			var ok bool
			switch a {
			case "--resource":
				ok = idValue(u, "resource", val, &resourceID)
			case "--annotation":
				ok = idValue(u, "annotation", val, &annotationID)
			case "--instrument":
				var value string
				if value, ok = val(); ok {
					ok = instrumentNamed(u, value, &instruments)
				}
			case "--repo":
				repo, ok = val()
			case "--root":
				rootFlag, ok = val()
			case "--runtime":
				_, ok = val()
				wantLocal = true
			case "--json":
				asJSON, ok = true, true
			case "--":
				// Every word after it is an id, whatever it begins with.
				positional = append(positional, args[i+1:]...)
				break options
			case "--help", "-h":
				fmt.Print(delegateUsage)
				return 0
			default:
				if strings.HasPrefix(a, "-") {
					return unknownArgument(u, a, yieldIDs)
				}
				positional = append(positional, a)
				ok = true
			}
			if !ok {
				return 1
			}
			continue
		}
		switch a {
		case "--delegate":
			delegate = true
		case "--language":
			// The flag a delegated yield has, read as it reads it.
			if _, ok := yieldJobFlags.take(u, a, val, given); !ok {
				return 1
			}
		case "--upload":
			if i+1 >= len(args) {
				u.Fail("Missing value for --upload")
				return 1
			}
			uploads = append(uploads, args[i+1])
			i++
		case "--name":
			if i+1 >= len(args) {
				u.Fail("Missing value for --name")
				return 1
			}
			name = args[i+1]
			i++
		case "--instrument":
			if i+1 >= len(args) {
				u.Fail("Missing value for --instrument")
				return 1
			}
			if !instrumentNamed(u, args[i+1], &instruments) {
				return 1
			}
			i++
		case "--repo":
			if i+1 >= len(args) {
				u.Fail("Missing value for --repo")
				return 1
			}
			repo = args[i+1]
			i++
		case "--root":
			if i+1 >= len(args) {
				u.Fail("Missing value for --root")
				return 1
			}
			rootFlag = args[i+1]
			i++
		case "--runtime":
			if i+1 >= len(args) {
				u.Fail("Missing value for --runtime")
				return 1
			}
			wantLocal = true
			i++
		case "--help", "-h":
			fmt.Print(yieldUsage)
			return 0
		default:
			u.Fail("Unknown argument: %s", args[i])
			return 1
		}
	}
	if delegate {
		if len(instruments) > 0 {
			return instrumentDelegated(u)
		}
		if !fillIDs(u, yieldIDs, positional, &resourceID, &annotationID) {
			return 1
		}
		if resourceID == "" {
			fmt.Print(delegateUsage)
			return 1
		}
		// What the job is asked to make is read before anything is gathered:
		// a job the gateway would refuse is refused here, before the caller
		// has paid for a gather.
		maps.Copy(given, yieldJobStates)
		var request api.GenerationJobRequest
		if err := jobParams(given, yieldJobFlags, &request, "--delegate"); err != nil {
			u.Fail("%v", err)
			fmt.Fprintln(os.Stderr, "  xynoros yield --delegate --help")
			return 1
		}
		rid, ok := parsed(u, "resource", resourceID, api.ParseResourceId)
		if !ok {
			return 1
		}
		var aid api.AnnotationId
		if annotationID != "" {
			if aid, ok = parsed(u, "annotation", annotationID, api.ParseAnnotationId); !ok {
				return 1
			}
		}
		sess, ok := launcher.VerbSession(u, "yield", repo, rootFlag, wantLocal, jobChannels...)
		if !ok {
			return 1
		}
		defer sess.Close()
		if request.Language, ok = yieldLanguage(u, given); !ok {
			return 1
		}
		return runYieldDelegate(u, sess, rid, aid, request, asJSON)
	}
	if len(uploads) == 0 {
		fmt.Print(yieldUsage)
		return 1
	}
	if name != "" && len(uploads) > 1 {
		u.Fail("--name applies to a single --upload only.")
		return 1
	}

	target, ok := launcher.SelectVerbStack(u, "yield", launcher.LoadStackSet(), repo, rootFlag, wantLocal)
	if !ok {
		return 1
	}
	base, ok := launcher.StackBase(u, target, "yield")
	if !ok {
		return 1
	}
	key, root := launcher.StackKey(target), ""
	if target.Codespace != nil {
		// Storage URIs are repo-relative; for a codespace target the cwd's
		// clone is the only tree that can anchor them.
		var err error
		if root, err = launcher.CwdKBRoot(); err != nil {
			u.Fail("%v", err)
			return 1
		}
		if root == "" {
			u.Fail("yield --upload against a codespace needs a local clone of %s to anchor repo-relative paths.", target.Codespace.Repo)
			fmt.Fprintln(os.Stderr, "  Run it from inside the clone.")
			return 1
		}
	} else {
		root = target.KBRoot
		if root == "" {
			var err error
			if root, err = launcher.CwdKBRoot(); err != nil {
				u.Fail("%v", err)
				return 1
			}
		}
		if root == "" {
			// A record can lack KBRoot; refuse plainly rather than let the
			// path check babble about a KB root named "".
			u.Fail("Cannot determine the KB root (the stack record predates root tracking, and the current directory is not inside a KB clone).")
			fmt.Fprintln(os.Stderr, "  Run yield from inside the KB clone, or set XYNOLOG_ROOT.")
			return 1
		}
	}

	sess, ok := launcher.LoadSession(u, "yield", key, base)
	if !ok {
		return 1
	}
	defer sess.Close()
	language, ok := yieldLanguage(u, given)
	if !ok {
		return 1
	}
	c := sess.Client()
	for _, up := range uploads {
		if code := yieldOne(u, c, root, up, name, language, madeWith(instruments)); code != 0 {
			return code
		}
	}
	return 0
}

// yieldLanguage is the language that what the verb yields is stated to be in:
// the one --language named, else the one this computer is set to, which is then
// said. nil: there is none. ok=false: what was named is no language, and that
// was said.
func yieldLanguage(u *launcher.UI, given map[string]any) (language *string, ok bool) {
	if named, isNamed := given["language"].(string); isNamed {
		tag := launcher.LanguageTag(named)
		if tag == "" {
			u.Fail("--language needs a language tag, such as en or pt-BR, and %q is none.", named)
			return nil, false
		}
		return &tag, true
	}
	language = computersLanguage()
	if language == nil {
		u.Note("No language is stated: this computer is set to none. --language <tag> states one.")
	} else {
		u.Note("The language stated is %s, which this computer is set to. --language <tag> states another.", *language)
	}
	return language, true
}

// computersLanguage is the language this computer is set to, as a request
// states one: nil where it is set to none.
func computersLanguage() *string {
	language := launcher.SystemLanguage()
	if language == "" {
		return nil
	}
	return &language
}

// yieldOne validates a file and uploads it as a resource (name, bytes,
// format, storageUri, language, instrument). Fail-fast: the first refusal or
// error stops the batch — partial silent success is how uploads get lost. An
// expired access token is renewed on the way, as for every call the session's
// client makes: plumbing, not the user's problem.
func yieldOne(u *launcher.UI, c *launcher.VerbClient, root, up, name string, language *string, instrument *[]api.Instrument) int {
	abs := up
	if !filepath.IsAbs(abs) {
		if a, err := filepath.Abs(abs); err == nil {
			abs = a
		}
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		u.Fail("%s is outside the KB root (%s) — storage URIs are repo-relative, and the content belongs in the repo.", up, root)
		fmt.Fprintf(os.Stderr, "  Copy it into the KB first:  cp %s %s/\n", up, root)
		return 1
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		u.Fail("cannot read %s: %v", up, err)
		return 1
	}
	rel = filepath.ToSlash(rel)
	if name == "" {
		b := filepath.Base(rel)
		name = strings.TrimSuffix(b, filepath.Ext(b))
	}
	// The format the extension names in the media-type registry. An
	// extension no row states uploads as octet-stream: the gateway's create
	// route stays the validator of record.
	format, ok := mediatypes.ForExtension(filepath.Ext(rel))
	if !ok {
		format = "application/octet-stream"
	}

	created, err := c.Yield.Resource(c.Context(), api.PutBinaryRequest{
		Name: name, File: api.ByteSourceOf(content), Format: format, StorageUri: "file://" + rel, Language: language, Instrument: instrument,
	}).Wait(c.Context())
	if err == nil {
		u.Ok("Yielded: %s → %s", up, created.ResourceId)
		return 0
	}
	refusal := c.Refusal(err)
	var rej *launcher.SessionRejected
	if errors.As(refusal, &rej) {
		return launcher.RejectedFail(u, "yield", rej)
	}
	var refused *xynolog.TransportError
	if errors.As(refusal, &refused) {
		if _, answered := refused.Status(); answered {
			u.Fail("Upload of %s failed: %s", up, refused.Message)
			return 1
		}
	}
	u.Fail("Gateway unreachable: %v", refusal)
	fmt.Fprintln(os.Stderr, "  Is the stack up?  xynoros status")
	return 1
}

// --- delegate mode: generation via the job lifecycle -------------------
//
// Unlike the upload above, delegate is not one request and its reply: it
// gathers context, creates a generation job, and follows it (job.go).

const yieldIDs = "xynoros yield --delegate [options] -- <resourceId> [<annotationId>]"

const delegateUsage = `Usage: xynoros yield --delegate <resourceId> [<annotationId>] --storage-uri <file://…> [options]

Generate a new resource from gathered context: derived from a whole resource,
or anchored to one annotation.

Options:
  --resource <id>      The resource to generate from (bare: first)
  --annotation <id>    One annotation in it to anchor the result to (bare: second)
  --storage-uri <uri>  Where the generated resource is written (required);
                       no file may be there
  --title <text>       Title for the generated resource (required)
  --prompt <text>      Instruction guiding the generation
  --language <tag>     The language the resource is written in, as a BCP-47 tag
                       (en, pt-BR); default: the one this computer is set to
  --task <t>           Framing: resource | answer | summary (or free text)
  --structure <s>      Shape: prose | sections | chat (or free text)
  --json               The completed job as JSON
  --repo <owner/name>  Target a codespace stack
  --root <path>        Target the stack of the knowledge base at path
  --runtime <rt>       Target a stack here

` + idsOrder + `

` + idsNote + `
  ` + yieldIDs + `

Requires a session:  xynoros login
`

// yieldJobFlags: the flag that gives each parameter of a delegated yield's
// job that a caller gives. Its context is gathered. Which of them the job
// requires is the generated GenerationJobRequest's to say (jobParams), and
// TestEveryYieldJobFlagGivesAParameter holds this table to it.
var yieldJobFlags = jobFlags{
	"--storage-uri": {"storageUri", flagText},
	"--title":       {"title", flagText},
	"--prompt":      {"prompt", flagText},
	"--language":    {"language", flagText},
	"--task":        {"task", flagText},
	"--structure":   {"structure", flagText},
}

// yieldJobStates: the parameters of a delegated yield's job that no caller
// gives, since the command says them: its job yields a resource.
var yieldJobStates = map[string]any{"yields": api.GenerationJobRequestYieldsResource}

func runYieldDelegate(u *launcher.UI, sess *launcher.Session, resourceID api.ResourceId, annotationID api.AnnotationId, request api.GenerationJobRequest, asJSON bool) int {
	c := sess.Client()
	if err := c.Reached(); err != nil {
		return busFail(u, "yield --delegate", err)
	}

	// Gather the grounding context first: a generation job requires it, and
	// its focus names the resource or annotation the generation is about.
	var gathered api.GatheredContext
	if !annotationID.IsZero() {
		complete, err := c.Gather.Annotation(resourceID, annotationID, &api.GatherAnnotationOptions{}).Wait(c.Context())
		if err != nil {
			return busFail(u, "yield --delegate (gather)", c.Refusal(err))
		}
		gathered = complete.Response
	} else {
		var err error
		depth, maxResources := gatherDefaultDepth, gatherDefaultMaxResources
		includeContent, includeSummary := true, true
		gathered, err = c.Gather.Resource(c.Context(), resourceID, &api.GatherResourceOptions{
			Depth: &depth, MaxResources: &maxResources, IncludeContent: &includeContent, IncludeSummary: &includeSummary,
		})
		if err != nil {
			return busFail(u, "yield --delegate (gather)", c.Refusal(err))
		}
	}

	// A yield job's parameters are what it is asked to make and the context it
	// is made from. The context carries the ids: the dispatcher derives the
	// job's resource from its focus, so the command names none. The gather
	// above is what puts the right focus there: an annotation's with two
	// positionals, a resource's with one.
	var params api.GenerationJobParams
	asked, err := json.Marshal(request)
	if err == nil {
		err = json.Unmarshal(asked, &params)
	}
	if err != nil {
		u.Fail("yield --delegate: the job could not be described: %v", err)
		return 1
	}
	params.Context = gathered
	d := delegation{
		verb: "yield --delegate", doing: "Generating", failed: "Generation",
		check: "xynoros browse " + resourceID.String(),
	}
	done, ok := follow(u, c, d, c.Yield.Delegate(params, nil))
	if !ok {
		return 1
	}
	result, made, err := jobEnd(done)
	if err != nil {
		return d.endFail(u, done, err)
	}
	finished, isDone := result.(api.YieldJobDone)
	declined, isDecline := result.(api.JobDeclined)
	if result != nil && !isDone && !isDecline {
		return d.endFail(u, done, errors.New("the result of another kind of job"))
	}
	generated, isMade := made.(api.ResourceMade)
	// The exit code is a property of the outcome, not of the output format: it
	// says whether the resource that was asked for is there, by the record.
	code := 1
	if isMade {
		code = 0
	}
	switch {
	case asJSON:
		printJSON(u, done)
	case isMade:
		u.Ok("Yielded %s → %s %s", request.StorageUri, generated.ResourceId, u.Dim(generated.ResourceName))
		if finished.Truncated {
			u.Warn("It is cut off: the work stopped at its length limit.")
		}
		if isDecline {
			u.Warn("Declined all the same (%s): %s", declined.Reason, declineText(declined.Reason))
		}
	case isDecline:
		// Not a failure: the job ran and found nothing to work with, so this
		// is deliberately not a failure's wording.
		u.Fail("Declined (%s): %s", declined.Reason, declineText(declined.Reason))
		fmt.Fprintf(os.Stderr, "  Nothing was written to %s.\n", request.StorageUri)
	default:
		return d.endFail(u, done, errors.New("no resource made for it"))
	}
	return code
}

package verbs

// job.go — the job a delegated verb follows. `yield --delegate` and
// `mark --delegate` are not one request and its reply: each delegates a job
// through the SDK (Mark.Delegate, Yield.Delegate), whose follower creates it,
// and gives it again at each change of it until it ends. What is the
// launcher's here is the narration, and what the job's end is said as.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	launcher "github.com/xynolog/cli/internal/launcher"

	xynolog "github.com/xynolog/sdk/go"
	"github.com/xynolog/sdk/go/api"
	"github.com/xynolog/sdk/go/bus"
)

// jobChannels: the broadcast a delegated job is followed on, the dispatcher's
// word of how it stands. A delegated verb's client hears it, so its follower
// does (launcher.Session.Client).
var jobChannels = []bus.Channel{bus.JobAnnounce.Channel()}

// arrival is what the stream delivered on a channel: a frame, or, in place of
// one it refused, the refusal.
type arrival struct {
	frame   xynolog.Frame
	refused error
}

// arrivals is the frames of channels, delivered from when it is called, on
// one channel, until ctx is done; stop lets them go. The frames that arrive
// while nobody reads wait, in the order the stream delivered them, whatever
// their channel.
func arrivals(ctx context.Context, transport xynolog.Transport, channels []bus.Channel) (frames <-chan arrival, stop func(), err error) {
	reading, stop := context.WithCancel(ctx)
	listener, err := transport.Frames(reading, channels...)
	if err != nil {
		stop()
		return nil, nil, err
	}
	out := make(chan arrival)
	go func() {
		for frame, refused := range listener {
			select {
			case out <- arrival{frame: frame, refused: refused}:
			case <-reading.Done():
				return
			}
		}
	}()
	return out, stop, nil
}

// dropped is closed when the stream, once open, stops being open. What the
// gateway broadcast while it was down is not sent again, so a verb following
// broadcasts cannot know what it missed.
func dropped(ctx context.Context, transport xynolog.Transport) <-chan struct{} {
	out := make(chan struct{})
	go func() {
		opened := false
		for state := range transport.State().Changes(ctx) {
			if state == api.ConnectionStateOpen {
				opened = true
			} else if opened {
				close(out)
				return
			}
		}
	}()
	return out
}

// delegation is how a delegated verb names its job to a human: what it is
// doing ("Annotating res-1", "Generating"), a note on it ("highlighting"),
// what failed when it fails ("Annotation"), and the command that shows what
// the job has done.
type delegation struct {
	verb        string // names the verb in a refusal: "mark --delegate"
	doing, note string
	failed      string
	check       string
}

// jobStanding: how a job stands: what every job has, whatever its status;
// whether it waits for somebody to take it; and who has it or had it last, who
// asked for it to stop, how far it is, what became of the last attempt at it
// and what was made for it, nil where its status has none.
type jobStanding struct {
	metadata api.JobMetadata
	waits    bool
	taken    *jobTaken
	stop     *api.JobStopRequested
	progress *api.JobStoredProgress
	last     *api.JobLastAttempt
	made     *api.JobMade
}

// jobTaken: an attempt at a job: who took it, and when.
type jobTaken struct {
	attempt api.JobAttempt
	by      api.UserId
	at      string
}

// takenBefore: who had a job that ended without being done, nil when nobody
// had: it ended as it waited.
func takenBefore(attempt *api.JobAttempt, by *api.UserId, at *string) *jobTaken {
	if attempt == nil || by == nil || at == nil {
		return nil
	}
	return &jobTaken{*attempt, *by, *at}
}

// standingOf reads held, one of api.Job's members.
func standingOf(held any) (jobStanding, error) {
	switch job := held.(type) {
	case api.JobPending:
		return jobStanding{metadata: job.Metadata, waits: true, last: job.LastAttempt}, nil
	case api.JobRunning:
		return jobStanding{metadata: job.Metadata, taken: &jobTaken{job.Attempt, job.Holder, job.StartedAt}, stop: job.CancelRequested, progress: &job.Progress, last: job.LastAttempt}, nil
	case api.JobComplete:
		return jobStanding{metadata: job.Metadata, taken: &jobTaken{job.Attempt, job.Holder, job.StartedAt}, stop: job.CancelRequested, progress: &job.Progress, made: job.Made}, nil
	case api.JobFailed:
		return jobStanding{metadata: job.Metadata, taken: takenBefore(job.Attempt, job.Holder, job.StartedAt), stop: job.CancelRequested, progress: job.Progress, made: job.Made}, nil
	case api.JobCancelled:
		return jobStanding{metadata: job.Metadata, taken: takenBefore(job.Attempt, job.Holder, job.StartedAt), stop: &job.CancelRequested, progress: job.Progress, made: job.Made}, nil
	}
	return jobStanding{}, fmt.Errorf("a job in a state this launcher does not know: %T", held)
}

// doing: what the job's holder said last that they are doing, in the
// terminal's words; "" before they have said anything it has words for.
func (s jobStanding) doing() (string, error) {
	if s.progress == nil {
		return "", nil
	}
	reported, err := s.progress.Member()
	if err != nil {
		return "", err
	}
	// Before its first report a job's progress is an empty object.
	progress, ok := reported.(api.JobProgress)
	if !ok {
		return "", nil
	}
	return progressText(progress.Message), nil
}

// hadMade: what the record has of what was made for a job that did not come to
// what was asked: "" where that is nothing. Whoever asks again makes it twice,
// so it is said with the job's end.
func (s jobStanding) hadMade() (string, error) {
	if s.made == nil {
		return "", nil
	}
	member, err := s.made.Member()
	if err != nil {
		return "", err
	}
	switch made := member.(type) {
	case api.ResourceMade:
		return fmt.Sprintf("It had made a resource, which is there: %s %s", made.ResourceId, made.ResourceName), nil
	case api.AnnotationsMade:
		if made.Annotations == 0 {
			return "", nil
		}
		are := "are"
		if made.Annotations == 1 {
			are = "is"
		}
		return fmt.Sprintf("It had made %s, which %s there", plural(made.Annotations, "annotation"), are), nil
	case api.AnchoredTextMade:
		return "What it found of the resource's text is in the record", nil
	}
	return "", fmt.Errorf("a job made what this launcher does not know: %T", member)
}

// narration: what was said of a job so far. Each copy of the job is all of it,
// so most of what one holds was said at the one before.
type narration struct {
	waits    bool           // that it waits was said
	attempt  api.JobAttempt // the last attempt said to be over
	taken    api.JobAttempt // the last attempt said to be somebody's
	stop     bool           // that it is asked to stop was said
	progress string         // the last progress said
}

// news: what is to be said of the job now that it stands so, and was not yet:
// an attempt that is over without the job being done, that it waits, who took
// it, who asked for it to stop, and how far it is.
func (n *narration) news(job jobStanding) ([]string, error) {
	var said []string
	if last := job.last; last != nil && last.Attempt > n.attempt {
		n.attempt, n.progress, n.waits = last.Attempt, "", true
		ended := "was given back"
		if last.Error != nil {
			ended = fmt.Sprintf("failed (%s)", *last.Error)
		}
		said = append(said, fmt.Sprintf("Attempt %d %s; the job waits to be done again", last.Attempt, ended))
	}
	if job.waits && !n.waits {
		n.waits = true
		since, err := byTheClock(job.metadata.Created)
		if err != nil {
			return said, err
		}
		said = append(said, "It waits for somebody to take it, since "+since)
	}
	if taken := job.taken; taken != nil && taken.attempt > n.taken {
		n.taken = taken.attempt
		at, err := byTheClock(taken.at)
		if err != nil {
			return said, err
		}
		said = append(said, fmt.Sprintf("Taken by %s at %s", taken.by, at))
	}
	if stop := job.stop; stop != nil && !n.stop {
		n.stop = true
		at, err := byTheClock(stop.At)
		if err != nil {
			return said, err
		}
		said = append(said, fmt.Sprintf("%s asked for it to stop at %s", stop.By, at))
	}
	doing, err := job.doing()
	if err != nil {
		return said, err
	}
	if doing != "" && doing != n.progress {
		n.progress = doing
		said = append(said, doing)
	}
	return said, nil
}

// byTheClock: an instant a job states, by the clock of whoever reads it.
func byTheClock(stated string) (string, error) {
	at, err := time.Parse(time.RFC3339, stated)
	if err != nil {
		return "", err
	}
	return at.Local().Format("2006-01-02 15:04:05"), nil
}

// mayBeAsked: what is to be said under a failure that came before the queue
// named the job; "" where the job was not asked for. A request that nobody
// answered in time was sent all the same, and asking again is asking twice.
func mayBeAsked(err error) string {
	var failed *xynolog.BusRequestError
	if errors.As(err, &failed) && failed.Code == api.BusRequestErrorCodeTimeout {
		return "The job may have been asked for all the same. Asked for again, it is done twice."
	}
	return ""
}

// follow narrates job until it ends: its id as soon as the queue names it, and
// what each copy of it has that is news (narration). It gives
// the job, complete. ok=false: the job failed or was cancelled, or could not be
// created or followed, and that was said, with what was made for it before. All
// of it is on stderr: what the verb prints is the job's end.
func follow(u *launcher.UI, c *launcher.VerbClient, d delegation, job *xynolog.Delegation) (done api.JobComplete, ok bool) {
	var jobID api.JobId
	var said narration
	var standing jobStanding
	for copied, err := range job.Events(c.Context()) {
		if err != nil {
			var ended *xynolog.JobError
			switch {
			case errors.As(err, &ended):
				u.Fail("%s failed: %s", d.failed, ended.Message)
				d.sayWhatItHadMade(u, standing)
				fmt.Fprintln(os.Stderr, "  What the job did:  "+d.check)
			case jobID.IsZero():
				busFail(u, d.verb, c.Refusal(err))
				if asked := mayBeAsked(err); asked != "" {
					fmt.Fprintln(os.Stderr, "  "+asked)
					fmt.Fprintln(os.Stderr, "  What the job did:  "+d.check)
				}
			default:
				refused := c.Refusal(err)
				var rej *launcher.SessionRejected
				if errors.As(refused, &rej) {
					launcher.RejectedFail(u, d.verb, rej)
					break
				}
				u.Fail("%s: %v.", d.verb, refused)
				fmt.Fprintln(os.Stderr, "  What the job did:  "+d.check)
			}
			return done, false
		}
		held, unread := copied.Member()
		if unread == nil {
			standing, unread = standingOf(held)
		}
		if unread != nil {
			u.Fail("%s: %v.", d.verb, unread)
			return done, false
		}
		if jobID.IsZero() {
			jobID = standing.metadata.Id
			note := "job " + jobID.String()
			if d.note != "" {
				note = d.note + "; " + note
			}
			u.Note("%s %s", d.doing, u.Dim("("+note+")"))
		}
		news, unread := said.news(standing)
		for _, line := range news {
			u.Note("%s", u.Dim(line))
		}
		if unread != nil {
			u.Fail("%s: how job %s stands cannot be read: %v.", d.verb, jobID, unread)
			return done, false
		}
		if complete, is := held.(api.JobComplete); is {
			return complete, true
		}
	}
	// Events ends with neither an end nor a failure once its context is done:
	// the session ended, and why is what the verb says.
	if ended := context.Cause(c.Context()); ended != nil {
		busFail(u, d.verb, ended)
		return done, false
	}
	u.Fail("%s: job %s was no longer followed before it completed.", d.verb, jobID)
	return done, false
}

// wireMembers: the members a generated type names, each with whether its
// schema requires it. The generator writes `omitempty` on every member a
// schema leaves optional, and on no other.
func wireMembers(generated reflect.Type) map[string]bool {
	members := map[string]bool{}
	for i := 0; i < generated.NumField(); i++ {
		field := generated.Field(i)
		members[wireName(field)] = !strings.Contains(field.Tag.Get("json"), ",omitempty")
	}
	return members
}

// wireName: the name a generated field is written under.
func wireName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return name
}

// sortedNames: a map's keys, in the order a message lists them.
func sortedNames[V any](named map[string]V) []string {
	names := make([]string, 0, len(named))
	for name := range named {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// flagKind: how the value of a job flag is read.
type flagKind int

const (
	flagText     flagKind = iota // --flag <text>
	flagList                     // --flag <text>, repeatable
	flagSet                      // --flag, with no value: true
	flagPositive                 // --flag <n>, a number above 0
)

// jobFlag: the flag that gives one parameter of a delegated job.
type jobFlag struct {
	param string // the parameter's name in the job's schema
	kind  flagKind
}

// jobFlags: the flags that give a delegated verb's job its parameters.
type jobFlags map[string]jobFlag

// take reads the argument a, when it is one of these flags, into given under
// its parameter's name. taken=false: it is not one, and nothing was read.
// ok=false: its value is missing or is not one its kind reads, and that was
// said.
func (flags jobFlags) take(u *launcher.UI, a string, val func() (string, bool), given map[string]any) (taken, ok bool) {
	flag, taken := flags[a]
	if !taken {
		return false, true
	}
	if flag.kind == flagSet {
		given[flag.param] = true
		return true, true
	}
	v, ok := val()
	if !ok {
		return true, false
	}
	switch flag.kind {
	case flagText:
		// An empty text gives nothing: it is how a script leaves an option
		// out, and a parameter the job requires is then one it was not given.
		if v != "" {
			given[flag.param] = v
		}
	case flagList:
		list, _ := given[flag.param].([]string)
		given[flag.param] = append(list, v)
	case flagPositive:
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n <= 0 || math.IsInf(n, 0) || math.IsNaN(n) {
			u.Fail("%s wants a number above 0, got %q", a, v)
			return true, false
		}
		given[flag.param] = n
	}
	return true, true
}

// flagOf: the flag that gives a parameter, "" when none does.
func (flags jobFlags) flagOf(param string) string {
	for name, flag := range flags {
		if flag.param == param {
			return name
		}
	}
	return ""
}

// jobParams reads what a verb's flags gave into params, a pointer to the
// generated type of one job's parameters, and refuses what the job's schema
// refuses: a parameter it does not name, a required one that was not given,
// and a value outside an enumeration. Every refusal names the flag. job is how
// the verb names the job in one: "linking", "--delegate".
//
// `minLength` and `minItems` are not read here: the gateway holds every
// job:create to its schema. No flag gives an empty value in any case: an empty
// text gives nothing (take), and a list flag that is given gives an item.
func jobParams(given map[string]any, flags jobFlags, params any, job string) error {
	held := reflect.ValueOf(params).Elem()
	members := wireMembers(held.Type())
	for _, param := range sortedNames(given) {
		if _, named := members[param]; named {
			continue
		}
		var takes []string
		for member := range members {
			if flag := flags.flagOf(member); flag != "" {
				takes = append(takes, flag)
			}
		}
		sort.Strings(takes)
		return fmt.Errorf("%s takes no %s; it takes %s", job, flags.flagOf(param), strings.Join(takes, ", "))
	}
	for _, param := range sortedNames(members) {
		if _, isGiven := given[param]; !members[param] || isGiven {
			continue
		}
		flag := flags.flagOf(param)
		if flag == "" {
			return fmt.Errorf("%s needs the parameter %q, and no flag gives it", job, param)
		}
		return fmt.Errorf("%s needs %s", job, flag)
	}
	written, err := json.Marshal(given)
	if err == nil {
		err = json.Unmarshal(written, params)
	}
	if err != nil {
		return fmt.Errorf("%s: %v", job, err)
	}
	// A generated enumeration says whether a value is one of its own.
	for i := 0; i < held.NumField(); i++ {
		value := held.Field(i)
		if value.Kind() == reflect.Pointer {
			if value.IsNil() {
				continue
			}
			value = value.Elem()
		}
		if enumerated, is := value.Interface().(interface{ Valid() bool }); is && !enumerated.Valid() {
			return fmt.Errorf("%s takes no %s %q", job, flags.flagOf(wireName(held.Type().Field(i))), fmt.Sprint(value.Interface()))
		}
	}
	return nil
}

// jobEnd: what a completed job came to: what its holder said of the work, a
// member of api.JobResult, and what was made for it by the record, a member of
// api.JobMade; nil for one it has none of.
func jobEnd(done api.JobComplete) (result, made any, err error) {
	if done.Result != nil {
		if result, err = done.Result.Member(); err != nil {
			return nil, nil, err
		}
	}
	if done.Made != nil {
		if made, err = done.Made.Member(); err != nil {
			return nil, nil, err
		}
	}
	return result, made, nil
}

// sayWhatItHadMade says, under how the job ended, what the record has of what
// was made for it.
func (d delegation) sayWhatItHadMade(u *launcher.UI, job jobStanding) {
	made, err := job.hadMade()
	if err != nil {
		u.Fail("%s: what was made for job %s cannot be read: %v.", d.verb, job.metadata.Id, err)
	}
	if made != "" {
		fmt.Fprintln(os.Stderr, "  "+made)
	}
}

// endFail says that a job completed with an end that is not its verb's, and
// fails the command: a completion nobody can read is not a success.
func (d delegation) endFail(u *launcher.UI, done api.JobComplete, err error) int {
	u.Fail("Job %s completed with %v", done.Metadata.Id, err)
	fmt.Fprintln(os.Stderr, "  What the job did:  "+d.check)
	return 1
}

// declineText renders a decline reason as English terminal copy — the sibling
// of progressText below, and for the same reason: the wire carries a CODE, and
// each client owns its words. react-ui translates these reasons into 29
// locales; a terminal is English-only by design, which is exactly why the
// gateway must not compose the sentence for both.
//
// An unrecognized reason falls back to the raw code rather than an empty
// string: for a CLI a bare token is still diagnostic, and a decline the user
// cannot name is worse than an ugly one.
func declineText(reason api.JobDeclinedReason) string {
	switch reason {
	case "no-text-layer":
		return "this PDF is a scan whose text could not be recognized, so there was nothing to annotate"
	case "encrypted":
		return "this PDF is password-protected, so its text could not be read"
	case "corrupt":
		return "this PDF could not be read — the file may be damaged"
	case "too-large":
		return "this document is too large to extract text from"
	case "language-not-taken":
		return "this PDF is a scan in a language whose text cannot be recognized, so there was nothing to annotate"
	case "empty":
		return "this document has no text to annotate"
	}
	return string(reason)
}

// progressText renders a JobProgressMessage code as English terminal copy.
// The wire deliberately carries no sentence — every client owns its words
// (react-ui translates into 29 locales; this terminal is English-only by
// design). Decodes the union through its raw JSON into one flat shape:
// what is said goes by the code, and a code this launcher does not know has no
// member of the generated union to be. An unknown or absent
// code renders "", and the caller prints nothing for it: a new code degrades
// legibly instead of breaking an old launcher. "complete-created" states what
// the holder sent, one that was there already included: how many were made is
// the record's to say, and the job's end says it.
func progressText(m *api.JobProgressMessage) string {
	if m == nil {
		return ""
	}
	raw, err := m.MarshalJSON()
	if err != nil {
		return ""
	}
	var flat struct {
		Code       string `json:"code"`
		EntityType string `json:"entityType"`
		Count      int    `json:"count"`
	}
	if json.Unmarshal(raw, &flat) != nil {
		return ""
	}
	switch flat.Code {
	case "loading":
		return "Loading resource"
	case "analyzing":
		return "Analyzing text"
	case "analyzing-tags":
		return "Analyzing text for tags"
	case "generating-resource":
		return "Generating resource"
	case "creating-resource":
		return "Creating resource"
	case "complete-generated":
		return "Created resource"
	case "detecting-entities":
		return fmt.Sprintf("Detecting %s entities", flat.EntityType)
	case "creating-annotations":
		return fmt.Sprintf("Creating %d annotations", flat.Count)
	case "creating-tag-annotations":
		return fmt.Sprintf("Creating %d tag annotations", flat.Count)
	case "complete-created":
		return "Finished annotating"
	default:
		return ""
	}
}

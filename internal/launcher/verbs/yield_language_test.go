package verbs

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	launcher "github.com/xynoros/cli/internal/launcher"
	"github.com/xynoros/cli/internal/launcher/harness"

	"github.com/xynolog/sdk/go/xynologtest"
)

// uploadedIn uploads two files with flags beside them, and returns the
// language each upload stated, "" for one that stated none, and what the
// command said on stderr.
func uploadedIn(t *testing.T, flags ...string) (stated []string, said string) {
	t.Helper()
	gateway := newGatewayStub(t, func(string) bool { return true })
	root := uploadingFrom(t, gateway)
	args := slices.Clone(flags)
	for _, name := range []string{"one.md", "two.md"} {
		file := filepath.Join(root, name)
		if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--upload", file)
	}
	_, said = harness.CaptureOutput(t, func() {
		if code := Yield(args); code != 0 {
			t.Errorf("yield --upload: exit %d", code)
		}
	})
	return gateway.uploadedAs("language"), said
}

// Written as a tag is, however the caller wrote it.
func TestAnUploadStatesTheLanguageItsCallerNamed(t *testing.T) {
	for _, named := range []string{"pt-BR", "pt-br", "pt_BR"} {
		stated, said := uploadedIn(t, "--language", named)
		if want := []string{"pt-BR", "pt-BR"}; !slices.Equal(stated, want) {
			t.Errorf("with --language %s the uploads state %q, want %q", named, stated, want)
		}
		if strings.Contains(said, "language") {
			t.Errorf("a caller who named the language is told of it:\n%s", said)
		}
	}
}

// onEachComputer runs test on a computer that is set to a language, and on one
// that is set to none, with that language, or "". On Windows a test can't set
// the computer's language, so there it runs twice as the computer is.
func onEachComputer(t *testing.T, test func(t *testing.T, computers string)) {
	for _, computer := range []struct {
		name   string
		locale string
		tools  string // where the system's own tools are looked for
	}{
		{"set to a language", "pt_BR.UTF-8", os.Getenv("PATH")},
		{"set to none", "C", t.TempDir()},
	} {
		t.Run(computer.name, func(t *testing.T) {
			t.Setenv("LC_ALL", computer.locale)
			t.Setenv("PATH", computer.tools)
			test(t, launcher.SystemLanguage())
		})
	}
}

// toldOf holds that a command said once, and only once, which language the
// computer is set to, or that it is set to none.
func toldOf(t *testing.T, computers, said string) {
	t.Helper()
	told := "No language is stated"
	if computers != "" {
		told = "The language stated is " + computers
	}
	if n := strings.Count(said, told); n != 1 {
		t.Errorf("%q is said %d times:\n%s", told, n, said)
	}
	harness.MustContainAll(t, "what is said of the language", said, "--language <tag>")
}

// With no --language, or an empty one, a file is in the language the computer
// is set to.
func TestAnUploadWithoutALanguageStatesTheComputers(t *testing.T) {
	onEachComputer(t, func(t *testing.T, computers string) {
		for _, flags := range [][]string{nil, {"--language", ""}} {
			stated, said := uploadedIn(t, flags...)
			if want := []string{computers, computers}; !slices.Equal(stated, want) {
				t.Errorf("with %q the uploads state %q, want %q", flags, stated, want)
			}
			toldOf(t, computers, said)
		}
	})
}

// languageAsked is the language that the one job created on fake is asked to
// write in, "" where it is asked for none.
func languageAsked(t *testing.T, fake *xynologtest.FaultyTransport) string {
	t.Helper()
	creates := requestsOf(fake, creating)
	if len(creates) != 1 {
		t.Fatalf("created %d jobs, want one", len(creates))
	}
	var asked struct {
		Job struct {
			Params struct {
				Language string `json:"language"`
			} `json:"params"`
		} `json:"job"`
	}
	if err := json.Unmarshal(creates[0].Payload, &asked); err != nil {
		t.Fatal(err)
	}
	return asked.Job.Params.Language
}

const madeOfIt = `,"result":{"truncated":false,"citations":0,"citationsDropped":0},"made":{"resourceId":"res-new","resourceName":"Derived"}`

// A generated resource is written in the language --language names, and
// without it in the one the computer is set to.
func TestADelegatedYieldIsInTheSameLanguageAsAnUpload(t *testing.T) {
	onEachComputer(t, func(t *testing.T, computers string) {
		for _, c := range []struct {
			flags []string
			want  string
		}{{nil, computers}, {[]string{"--language", "de"}, "de"}} {
			fake, restore := withFake(t)
			code, said := delegated(t, fake, yielded(madeOfIt), c.flags...)
			if code != 0 {
				t.Errorf("with %q: exit %d\n%s", c.flags, code, said)
			}
			if got := languageAsked(t, fake); got != c.want {
				t.Errorf("with %q the job is asked for %q, want %q", c.flags, got, c.want)
			}
			if c.flags == nil {
				toldOf(t, computers, said)
			}
			restore()
		}
	})
}

// The tools that make a resource state the computer's language for an agent
// that names none, and the one it names otherwise.
func TestAToolThatMakesAResourceStatesALanguage(t *testing.T) {
	onEachComputer(t, func(t *testing.T, computers string) {
		for _, c := range []struct {
			named any
			want  string
		}{{nil, computers}, {"de", "de"}} {
			cs, fake, gateway := mcpFixture(t)
			with := func(args map[string]any) map[string]any {
				args = maps.Clone(args)
				if c.named != nil {
					args["language"] = c.named
				}
				return args
			}
			if result := callTool(t, cs, "yield_resource", with(mcpWrites["yield_resource"].args)); result.IsError {
				t.Fatalf("yield_resource is refused:\n%s", said(result))
			}
			if got := gateway.uploadedAs("language"); !slices.Equal(got, []string{c.want}) {
				t.Errorf("with %v, yield_resource states %q, want %q", c.named, got, c.want)
			}
			generatedByTool(t, cs, fake, with(map[string]any{
				"resourceId": "res-1", "annotationId": "ann-1", "title": "Derived", "storageUri": "file://generated/out.md"}))
			if got := languageAsked(t, fake); got != c.want {
				t.Errorf("with %v, yield_generate's job is asked for %q, want %q", c.named, got, c.want)
			}
		}
	})
}

// A language is recorded with its file, so what is no tag is refused before
// anything is sent.
func TestAnUploadRefusesALanguageThatIsNoTag(t *testing.T) {
	gateway := newGatewayStub(t, func(string) bool { return true })
	file := filepath.Join(uploadingFrom(t, gateway), "notes.md")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"English", "C", " "} {
		_, errOut := harness.CaptureOutput(t, func() {
			if code := Yield([]string{"--upload", file, "--language", tag}); code == 0 {
				t.Errorf("--language %q is taken", tag)
			}
		})
		harness.MustContainAll(t, "the refusal", errOut, "--language needs a language tag", "pt-BR")
	}
	if sent := gateway.uploadedAs("language"); len(sent) != 0 {
		t.Errorf("%d uploads were sent", len(sent))
	}
}

// --language is one flag of the verb: given before --delegate it is the
// generated resource's, as it is after it.
func TestALanguageBeforeDelegateIsTheJobs(t *testing.T) {
	_, errOut := harness.CaptureOutput(t, func() {
		if code := Yield([]string{"--language", "de", "--delegate", "res-1"}); code == 0 {
			t.Error("a delegated yield with no title is taken")
		}
	})
	harness.MustContainAll(t, "the refusal", errOut, "--delegate needs ")
	if strings.Contains(errOut, "Unknown argument") {
		t.Errorf("--language is not known before --delegate:\n%s", errOut)
	}
}

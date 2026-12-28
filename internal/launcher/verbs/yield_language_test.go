package verbs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	launcher "github.com/xynolog/cli/internal/launcher"
	"github.com/xynolog/cli/internal/launcher/harness"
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

// With no --language, or an empty one, a file is in the language the computer
// is set to, and the caller is told once which that is, or that there is none.
func TestAnUploadWithoutALanguageStatesTheComputers(t *testing.T) {
	for _, set := range []struct {
		name   string
		locale string
		tools  string // where the system's own tools are looked for
	}{
		{"to a language", "pt_BR.UTF-8", os.Getenv("PATH")},
		{"to none", "C", t.TempDir()},
	} {
		for _, flags := range [][]string{nil, {"--language", ""}} {
			t.Run(set.name+", "+strings.Join(flags, " "), func(t *testing.T) {
				t.Setenv("LC_ALL", set.locale)
				t.Setenv("PATH", set.tools)
				computers := launcher.SystemLanguage()
				stated, said := uploadedIn(t, flags...)
				if want := []string{computers, computers}; !slices.Equal(stated, want) {
					t.Errorf("the uploads state %q, want %q", stated, want)
				}
				told := "No language is stated"
				if computers != "" {
					told = "The language stated is " + computers
				}
				if n := strings.Count(said, told); n != 1 {
					t.Errorf("%q is said %d times:\n%s", told, n, said)
				}
				harness.MustContainAll(t, "what is said of the language", said, "--language <tag>")
			})
		}
	}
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

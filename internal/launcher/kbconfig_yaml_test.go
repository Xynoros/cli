package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xynoros/cli/internal/launcher/stack"

	"github.com/xynolog/sdk/go/servicetables"
)

// A root whose config.yaml does not hold is refused however a command finds
// it — by --root, by XYNOLOG_ROOT, from the working directory — naming the
// line of each place, and the working directory's refusal is no "not inside
// a knowledge base".
func TestABrokenProjectFileIsRefusedAtItsLine(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, servicetables.ArchivistLayout.Folder), 0o755); err != nil {
		t.Fatal(err)
	}
	yamlFile := "project:\n  name: kb\ngit:\n  sync: true\nsite:\n  domian: example.org:kb\n  siteName: KB\n"
	if err := os.WriteFile(filepath.Join(root, servicetables.ArchivistLayout.Files.ProjectFile.Path), []byte(yamlFile), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := resolveRootArg(root)
	var refused *stack.Refused
	if !errors.As(err, &refused) {
		t.Fatalf("--root of a broken config.yaml must be refused by its schema, and resolving it said %v", err)
	}
	lines := map[string]int{}
	for _, refusal := range refused.Refusals {
		lines[refusal.Reason+" "+refusal.At] = refusal.Line
	}
	if lines["unknown-field /site/domian"] != 6 || lines["missing-required /site/domain"] != 5 {
		t.Errorf("the misspelled domain is on line 6, in the site on line 5: %+v", refused.Refusals)
	}

	t.Setenv("XYNOLOG_ROOT", root)
	if _, _, _, err := resolveKBRoot(); !errors.As(err, &refused) {
		t.Errorf("XYNOLOG_ROOT naming a broken config.yaml must be refused, and resolving it said %v", err)
	}
	if found, err := CwdKBRoot(); !projectFileRefused(err) {
		t.Errorf("the working directory's broken config.yaml read as %q, %v: a refusal, not \"not inside a clone\"", found, err)
	}

	t.Setenv("XYNOLOG_ROOT", "")
	t.Chdir(filepath.Join(root, servicetables.ArchivistLayout.Folder))
	if _, _, _, err := resolveKBRoot(); !errors.As(err, &refused) {
		t.Errorf("a broken config.yaml found from the working directory must be refused, and resolving it said %v", err)
	}
}

// A config.yaml that is not YAML at all is refused as a root, as one that
// does not hold to its schema is.
func TestAProjectFileThatIsNotYAMLIsRefused(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, servicetables.ArchivistLayout.Folder), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, servicetables.ArchivistLayout.Files.ProjectFile.Path), []byte("project: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveRootArg(root); !projectFileRefused(err) || !strings.Contains(err.Error(), filepath.FromSlash(servicetables.ArchivistLayout.Files.ProjectFile.Path)) {
		t.Errorf("a config.yaml that is not YAML must be refused as a root, naming it, and resolving it said %v", err)
	}
}

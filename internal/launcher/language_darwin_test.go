//go:build darwin

package launcher

import (
	"os"
	"path/filepath"
	"testing"
)

// macOS lists the languages a person prefers, the first one first, and quotes
// a tag that is more than letters.
func TestTheComputersLanguageIsTheFirstOneMacOSPrefers(t *testing.T) {
	for _, c := range []struct{ name, script, want string }{
		{"several", `printf '(\n    "pt-BR",\n    "en-US"\n)\n'`, "pt-BR"},
		{"one, of letters alone", `printf '(\n    de\n)\n'`, "de"},
		{"none", `printf '(\n)\n'`, ""},
		{"no such setting", `exit 1`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			tools := t.TempDir()
			script := "#!/bin/sh\n[ \"$*\" = 'read -g AppleLanguages' ] || exit 2\n" + c.script + "\n"
			if err := os.WriteFile(filepath.Join(tools, "defaults"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", tools)
			if got := SystemLanguage(); got != c.want {
				t.Errorf("the computer's language is %q, want %q", got, c.want)
			}
		})
	}
}

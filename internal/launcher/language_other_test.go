//go:build !darwin && !windows

package launcher

import "testing"

// The first of the three that is set decides, also where it names no language.
func TestTheComputersLanguageIsTheLocalesOfItsMessages(t *testing.T) {
	for _, c := range []struct{ name, all, messages, lang, want string }{
		{"LANG alone", "", "", "pt_BR.UTF-8", "pt-BR"},
		{"LC_MESSAGES before LANG", "", "de_DE.UTF-8", "pt_BR.UTF-8", "de-DE"},
		{"LC_ALL before both", "fr_FR.UTF-8", "de_DE.UTF-8", "pt_BR.UTF-8", "fr-FR"},
		{"LC_ALL names none", "C", "de_DE.UTF-8", "pt_BR.UTF-8", ""},
		{"nothing is set", "", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("LC_ALL", c.all)
			t.Setenv("LC_MESSAGES", c.messages)
			t.Setenv("LANG", c.lang)
			if got := SystemLanguage(); got != c.want {
				t.Errorf("the computer's language is %q, want %q", got, c.want)
			}
		})
	}
}

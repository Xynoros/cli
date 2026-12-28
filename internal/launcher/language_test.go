package launcher

import "testing"

// A locale's name is not a language tag, and one that says no language gives
// none: a file is not said to be in English because a server has LANG=C.
func TestALanguageIsReadFromWhatASystemSays(t *testing.T) {
	for said, want := range map[string]string{
		"en-US":       "en-US",
		"de":          "de",
		"nb-NO":       "nb-NO",
		"zh-Hant-TW":  "zh-Hant-TW",
		"pt_BR.UTF-8": "pt-BR",
		"de_DE@euro":  "de-DE",
		"iw_IL.UTF-8": "he-IL",
		"":            "",
		"C":           "",
		"C.UTF-8":     "",
		"POSIX":       "",
		"und":         "",
	} {
		if got := LanguageTag(said); got != want {
			t.Errorf("%q is read as %q, want %q", said, got, want)
		}
	}
}

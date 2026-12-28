package launcher

import (
	"strings"

	"golang.org/x/text/language"
)

// LanguageTag is the BCP 47 tag of the language that said names, a tag or the
// name of a POSIX locale (`pt_BR.UTF-8`, `de_DE@euro`), and "" where it names
// none, as the locale `C` does.
func LanguageTag(said string) string {
	name, _, _ := strings.Cut(said, ".")
	name, _, _ = strings.Cut(name, "@")
	tag, err := language.Parse(name)
	if err != nil || tag == language.Und {
		return ""
	}
	return tag.String()
}

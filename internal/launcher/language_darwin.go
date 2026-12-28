//go:build darwin

package launcher

import "strings"

// SystemLanguage is the language this computer is set to, as a BCP 47 tag: the
// first of the preferred languages in System Settings. "" where it has none.
func SystemLanguage() string {
	// An array as `defaults` writes one: a line for each language, between a
	// line with "(" and one with ")".
	preferred, err := capture("defaults", "read", "-g", "AppleLanguages")
	if err != nil {
		return ""
	}
	for line := range strings.Lines(preferred) {
		if name := strings.Trim(line, "(),\" \n"); name != "" {
			return LanguageTag(name)
		}
	}
	return ""
}

//go:build !darwin && !windows

package launcher

import "os"

// SystemLanguage is the language this computer is set to, as a BCP 47 tag: the
// locale of its messages, which is the first of these variables that is set
// (POSIX, Base Definitions, 8.2). "" where that names no language.
func SystemLanguage() string {
	for _, variable := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if locale := os.Getenv(variable); locale != "" {
			return LanguageTag(locale)
		}
	}
	return ""
}

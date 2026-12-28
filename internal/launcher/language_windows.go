//go:build windows

package launcher

import "golang.org/x/sys/windows"

// SystemLanguage is the language this computer is set to, as a BCP 47 tag: the
// first of the user's preferred display languages. "" where it has none.
func SystemLanguage() string {
	preferred, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil || len(preferred) == 0 {
		return ""
	}
	return LanguageTag(preferred[0])
}

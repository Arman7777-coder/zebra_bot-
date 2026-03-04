package lang

import "unicode"

// Detect returns "hy" if Armenian script is present, "ru" if Cyrillic,
// otherwise "en".
func Detect(text string) string {
	hasArmenian := false
	hasCyrillic := false
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Armenian):
			hasArmenian = true
		case unicode.In(r, unicode.Cyrillic):
			hasCyrillic = true
		}
	}
	if hasArmenian {
		return "hy"
	}
	if hasCyrillic {
		return "ru"
	}
	return "en"
}

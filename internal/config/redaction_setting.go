package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// The settings of the redaction section.
const (
	redactionLevelKey = "level"
	customPatternsKey = "custom_patterns"
)

// shownKeyLength is how many characters of an unknown key an error shows.
const shownKeyLength = 60

// unknownRedactionSettingError shows the key as the person wrote it, so that
// they can find it, and never its value.
func unknownRedactionSettingError(key *yaml.Node) error {
	if option := misspelledRedactionSetting(key.Value); option != "" {
		return fmt.Errorf("%s on line %d isn't a real option. Did you mean %q?", shownKey(key.Value), key.Line, option)
	}
	return fmt.Errorf("%s on line %d isn't a real option. The \"redaction\" section only has the options %q and %q", shownKey(key.Value), key.Line, redactionLevelKey, customPatternsKey)
}

// shownKey is the key in quotes, cut when it is very long. Quoting escapes
// control characters.
func shownKey(key string) string {
	if letters := []rune(key); len(letters) > shownKeyLength {
		key = string(letters[:shownKeyLength]) + "…"
	}
	return fmt.Sprintf("%q", key)
}

// misspelledRedactionSetting is the setting a key was meant to be, or empty.
// Case, hyphens and underscores do not count as mistakes.
func misspelledRedactionSetting(key string) string {
	written := settingLetters(key)
	if withinEdits(written, settingLetters(redactionLevelKey), 1) {
		return redactionLevelKey
	}
	if withinEdits(written, settingLetters(customPatternsKey), 3) {
		return customPatternsKey
	}
	return ""
}

func settingLetters(key string) string {
	return strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(key))
}

// withinEdits says whether adding, dropping or replacing at most limit letters
// turns a into b.
func withinEdits(a, b string, limit int) bool {
	if len(a) > len(b)+limit {
		return false
	}
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			replace := diagonal
			if a[i] != b[j] {
				replace++
			}
			diagonal = row[j+1]
			row[j+1] = min(replace, row[j+1]+1, row[j]+1)
		}
	}
	return row[len(b)] <= limit
}

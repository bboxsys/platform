package user

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxGroups is how many groups a user keeps.
	MaxGroups = 64
	// MaxGroupBytes is the longest name of a group a user keeps.
	MaxGroupBytes = 128
)

// CleanGroups answers the groups of an identity provider's token as
// User.Groups keeps them: trimmed, in the token's order, each once. An
// empty name, one longer than MaxGroupBytes and one that is not printable
// UTF-8 are dropped, and the names after the first MaxGroups that remain.
// It answers nil when none remains, and never changes groups.
func CleanGroups(groups []string) []string {
	var kept []string
	seen := make(map[string]bool)
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" || len(g) > MaxGroupBytes || seen[g] || !printable(g) {
			continue
		}
		seen[g] = true
		kept = append(kept, g)
		if len(kept) == MaxGroups {
			break
		}
	}
	return kept
}

// printable reports whether s is UTF-8 of printable characters alone. The
// replacement character counts as none: encoding/json writes it where a
// token held bytes that are not UTF-8.
func printable(s string) bool {
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

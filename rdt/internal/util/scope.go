package util

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/dlclark/regexp2"
	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

var (
	boldMarkdownRe = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	bulletPrefixRe = regexp.MustCompile(`^\s*(?:[-*•]|\d+[.)])\s+`)
	newlineSplitRe = regexp.MustCompile(`\n+`)
	sentenceGapRe  = regexp2.MustCompile(`(?<=[.!?])\s+(?=[A-Z])`, regexp2.None)
)

// RequestScope segments the user's list and sentences verbatim without inference.
func RequestScope(task string) []model.Requirement {
	cleaned := boldMarkdownRe.ReplaceAllString(task, "$1")
	rawLines := newlineSplitRe.Split(cleaned, -1)
	var parts []string
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(bulletPrefixRe.ReplaceAllString(line, ""))
		if trimmed == "" {
			continue
		}
		for _, seg := range splitByRegexp2(sentenceGapRe, trimmed) {
			if seg != "" && seg != "User clarification:" {
				parts = append(parts, seg)
			}
		}
	}
	out := make([]model.Requirement, len(parts))
	for i, text := range parts {
		out[i] = model.Requirement{
			ID:   "R" + strconv.Itoa(i+1),
			Text: text,
		}
	}
	return out
}

func NeedsScopePlanning(task string) bool {
	return len(RequestScope(task)) >= 5 || len(task) > 600
}

func splitByRegexp2(re *regexp2.Regexp, s string) []string {
	var parts []string
	last := 0
	m, _ := re.FindStringMatch(s)
	for m != nil {
		// Index and Length in regexp2 are rune offsets
		runes := []rune(s)
		parts = append(parts, string(runes[last:m.Index]))
		last = m.Index + m.Length
		m, _ = re.FindNextMatch(m)
	}
	runes := []rune(s)
	parts = append(parts, string(runes[last:]))
	return parts
}

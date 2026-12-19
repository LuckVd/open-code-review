// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"regexp"
	"unicode"
)

// script is a coarse Unicode script class used to compare the writing system
// of the user request with that of the model's user-facing response.
type script string

const (
	scriptLatin      script = "latin"
	scriptHan        script = "han"
	scriptKana       script = "kana"
	scriptHangul     script = "hangul"
	scriptCyrillic   script = "cyrillic"
	scriptGreek      script = "greek"
	scriptArabic     script = "arabic"
	scriptHebrew     script = "hebrew"
	scriptDevanagari script = "devanagari"
	scriptThai       script = "thai"
	scriptOther      script = "other"
)

const (
	// minVerdictLetters keeps short strings from producing a request-language
	// verdict: a smaller sample cannot tell prose from stray code tokens.
	minVerdictLetters = 6
	// verdictShare is the share the top script must hold over all letters for
	// the request-language verdict; below it the prose is too mixed to judge.
	verdictShare = 0.6
	// minWrongScriptLetters is the amount of foreign-script prose that marks
	// a response as written in the wrong language. It sits above ordinary
	// quoted words ("main", "feature", a Chinese path label) yet far below a
	// question in another language, so the corrective retry targets real
	// violations and not every embedded foreign name.
	minWrongScriptLetters = 12
)

// scriptTables maps each script name to its Unicode range table. Hiragana and
// Katakana share one verdict because Japanese text never uses one without the
// other in practice.
var scriptTables = []struct {
	name  script
	table *unicode.RangeTable
}{
	{scriptLatin, unicode.Latin},
	{scriptHan, unicode.Han},
	{scriptKana, unicode.Hiragana},
	{scriptKana, unicode.Katakana},
	{scriptHangul, unicode.Hangul},
	{scriptCyrillic, unicode.Cyrillic},
	{scriptGreek, unicode.Greek},
	{scriptArabic, unicode.Arabic},
	{scriptHebrew, unicode.Hebrew},
	{scriptDevanagari, unicode.Devanagari},
	{scriptThai, unicode.Thai},
}

// codeTokenPatterns match CLI vocabulary that is Latin by construction:
// backtick spans, slash commands (/review), options (--from), paths and
// dotted file names (src/main.go, README.md), and shouty refs (HEAD, ORIG_HEAD~1).
// Counting them as response language would flag every correct answer that
// embeds a command suggestion, so they are removed before scripts are counted.
var codeTokenPatterns = []*regexp.Regexp{
	regexp.MustCompile("`[^`]*`"),
	regexp.MustCompile(`(^|[\s\p{P}])/[\p{L}\p{N}][\p{L}\p{N}._/-]*`),
	regexp.MustCompile(`(^|[\s\p{P}])--?[\p{L}][\p{L}\p{N}_-]*`),
	regexp.MustCompile(`(^|[\s\p{P}])[\p{L}\p{N}_-]+(/[\p{L}\p{N}._-]+)+`),
	regexp.MustCompile(`(^|[\s\p{P}])[\p{L}\p{N}_-]+\.[\p{L}\p{N}_-]+`),
	regexp.MustCompile(`(^|[\s\p{P}])[\p{Lu}][\p{Lu}\p{N}_~^-]{2,}`),
}

// scriptCounts tallies the letters of text after removing code tokens, so the
// counts reflect prose only. Letters outside the listed tables land in
// scriptOther, which still counts as a foreign script for mismatch checks.
func scriptCounts(text string) map[script]int {
	for _, pattern := range codeTokenPatterns {
		text = pattern.ReplaceAllString(text, " ")
	}
	counts := make(map[script]int)
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		name := scriptOther
		for _, entry := range scriptTables {
			if unicode.Is(entry.table, r) {
				name = entry.name
				break
			}
		}
		counts[name]++
	}
	return counts
}

func totalLetters(counts map[script]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// proseScript returns the script of the dominant prose in text, or "" when the
// text is too short or too mixed for a confident verdict. It is applied to the
// user request to learn which script the response should be written in.
func proseScript(text string) script {
	counts := scriptCounts(text)
	total := totalLetters(counts)
	if total < minVerdictLetters {
		return ""
	}
	best, bestCount := script(""), 0
	for name, n := range counts {
		if n > bestCount {
			best, bestCount = name, n
		}
	}
	// A tie cannot pass the share bar, so the verdict never depends on map
	// iteration order.
	if best == "" || float64(bestCount) < verdictShare*float64(total) {
		return ""
	}
	return best
}

// offendingScript returns the script carrying enough foreign prose in
// response to mark the text as written in the wrong language, or "" when no
// script reaches the bar. request is the script the response should use.
func offendingScript(response string, request script) script {
	worst, worstCount := script(""), 0
	for name, n := range scriptCounts(response) {
		if name != request && n > worstCount {
			worst, worstCount = name, n
		}
	}
	if worst == "" || worstCount < minWrongScriptLetters {
		return ""
	}
	return worst
}

// scriptMismatch returns the script in which response, a model-authored
// user-facing string, is wrongly written relative to request, or "" when the
// pair does not warrant a corrective retry. Only confident violations count:
// an undetectable request language or a few foreign letters never trigger it.
func scriptMismatch(request, response string) script {
	requestScript := proseScript(request)
	if requestScript == "" {
		return ""
	}
	return offendingScript(response, requestScript)
}

// userFacingText returns the model-authored prose the user will read, or ""
// for intents that carry none. The reject hint is excluded on purpose: it is
// dominated by literal commands and flags, whose script says nothing about
// the response language.
func userFacingText(raw *rawIntent) string {
	switch raw.Action {
	case actionClarify:
		return raw.Question
	case actionReject:
		return raw.Reason
	default:
		return ""
	}
}

// scriptNames renders a script verdict as prose for the corrective retry.
var scriptNames = map[script]string{
	scriptLatin:      "the Latin script",
	scriptHan:        "Han characters",
	scriptKana:       "kana",
	scriptHangul:     "Hangul",
	scriptCyrillic:   "the Cyrillic script",
	scriptGreek:      "the Greek script",
	scriptArabic:     "the Arabic script",
	scriptHebrew:     "the Hebrew script",
	scriptDevanagari: "Devanagari",
	scriptThai:       "the Thai script",
	scriptOther:      "another script",
}

// scriptCorrection is appended to the user prompt of the corrective retry. It
// names both sides of the mismatch, restates the response-language rule, keeps
// honoring an explicit request for a different response language, and pins the
// protocol fields so the retry cannot drift into a different operation.
func scriptCorrection(found, expected script) string {
	return "Your previous response wrote the user-facing text in " + scriptNames[found] +
		", but the user request is written in " + scriptNames[expected] +
		". Call submit_intent again for this same request. Write question, reason, and hint in the language and script of the user request, unless the user explicitly requested a different response language. Keep schema keys, action values, missing slot names, CLI commands, flags, refs, and paths unchanged."
}

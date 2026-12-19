// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The parsing prompt asks the model to write user-facing strings in the
// language of the user request, but the parser passed the answer through
// verbatim, so a drifting model could ask an English request back in Finnish.
// This file adds a deterministic guard: compare the request and the reply, and
// on a confident mismatch spend one corrective tool call that rewrites only
// the user-facing strings. Every failure path keeps the original strings and
// the parsed action untouched, so the guard can only improve presentation.

// translateSystemPrompt drives the corrective call. It repairs presentation
// only: the action and every structured field of the original call are final.
const translateSystemPrompt = `You repair one already-parsed submit_intent tool call whose user-facing strings are in the wrong language.

Rules:
- Return the same submit_intent tool call with the same action and the same structured fields.
- Rewrite only the user-facing strings: "question" for clarify, "reason" and "hint" for reject. Write them in the language of the user request. Honor an explicit request for a different response language. For mixed-language requests, use the language of the surrounding prose, not code, paths, or CLI flags.
- Translate the meaning of each string. Do not answer the question, do not invent content, and never add or drop missing slot names.
- Keep schema keys, action values, missing slot names, CLI commands, flags, refs, and paths unchanged.`

// alignLanguage rewrites raw.Question, raw.Reason, and raw.Hint when they are
// detectably in a different language than userText. Each string the action
// will actually show is judged on its own — clarify shows the question, reject
// shows the reason and the hint — so a drifted field cannot hide behind a
// correct sibling. Detection is coarse on purpose: it acts only on confident
// signals and keeps the original text whenever either side is unclassifiable.
// On a mismatch it makes exactly one corrective tool call and accepts the
// replacement only when the action is unchanged and the new text passes the
// same per-string consistency check.
func (p *Parser) alignLanguage(ctx context.Context, userText string, raw *rawIntent) {
	if p.llm == nil || !replyDrifts(userText, raw) {
		return
	}
	args, err := json.Marshal(raw)
	if err != nil {
		return
	}
	callCtx := ctx
	if p.timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeoutCause(ctx, p.timeout, errParserTimeout)
		defer cancel()
	}
	req := LLMRequest{
		System: translateSystemPrompt,
		User:   "User request:\n" + userText + "\n\nCurrent submit_intent arguments:\n" + string(args),
		Tool:   SubmitIntentTool(),
	}
	call, err := p.llm.CallTool(callCtx, req)
	if err != nil || call.Name != submitIntentToolName {
		return
	}
	var fixed rawIntent
	dec := json.NewDecoder(bytes.NewReader(call.Arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fixed); err != nil {
		return
	}
	if err := ensureEOF(dec); err != nil {
		return
	}
	if fixed.Action != raw.Action {
		return
	}
	switch raw.Action {
	case actionClarify:
		if q := strings.TrimSpace(fixed.Question); q != "" && languageConsistent(userText, q) {
			raw.Question = fixed.Question
		}
	case actionReject:
		if r := strings.TrimSpace(fixed.Reason); r != "" && languageConsistent(userText, r) {
			raw.Reason = fixed.Reason
		}
		if h := strings.TrimSpace(fixed.Hint); h != "" && languageConsistent(userText, h) {
			raw.Hint = fixed.Hint
		}
	}
}

// replyDrifts reports whether any user-facing string the parsed action will
// show is detectably in a different language than userText. The strings are
// judged individually: concatenating them would let a correct-language field
// mask a drifted one.
func replyDrifts(userText string, raw *rawIntent) bool {
	switch raw.Action {
	case actionClarify:
		return fieldDrifts(userText, raw.Question)
	case actionReject:
		return fieldDrifts(userText, raw.Reason) || fieldDrifts(userText, raw.Hint)
	default:
		return false
	}
}

// fieldDrifts reports whether one user-facing string is detectably in a
// different language than userText. A string is only shown when non-empty, so
// an empty field never drifts.
func fieldDrifts(userText, field string) bool {
	field = strings.TrimSpace(field)
	return field != "" && !languageConsistent(userText, field)
}

// scriptPriority orders scripts that tie in letter count. Japanese text
// virtually always carries kana, so kana evidence outranks Han when the two
// balance out; the rest of the order is arbitrary but fixed.
var scriptPriority = [...]string{"ja", "ko", "zh", "ru", "el", "ar", "he", "hi", "th"}

// scriptLanguage returns the dominant non-Latin writing system of text: "ja",
// "zh", "ru", and so on. ASCII letters carry no evidence — code, paths, CLI
// flags, and English prose are indistinguishable at the script level — so they
// are skipped. A script must contribute at least two letters and a fifth of
// all letters to win; anything less keeps "".
func scriptLanguage(text string) string {
	total := 0
	counts := map[string]int{}
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		switch {
		case r < utf8.RuneSelf: // ASCII: no script evidence
		case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			counts["ja"]++
		case unicode.Is(unicode.Hangul, r):
			counts["ko"]++
		case unicode.Is(unicode.Han, r):
			counts["zh"]++
		case unicode.Is(unicode.Cyrillic, r):
			counts["ru"]++
		case unicode.Is(unicode.Greek, r):
			counts["el"]++
		case unicode.Is(unicode.Arabic, r):
			counts["ar"]++
		case unicode.Is(unicode.Hebrew, r):
			counts["he"]++
		case unicode.Is(unicode.Devanagari, r):
			counts["hi"]++
		case unicode.Is(unicode.Thai, r):
			counts["th"]++
		}
	}
	best, bestN := "", 0
	for _, script := range scriptPriority {
		if n := counts[script]; n > bestN && n >= 2 && n*5 >= total {
			best, bestN = script, n
		}
	}
	return best
}

// accentedLatinLetters counts non-ASCII Latin letters. Written English needs
// none of them, while most other Latin-script languages cannot spell a full
// sentence without several.
func accentedLatinLetters(text string) int {
	n := 0
	for _, r := range text {
		if r >= utf8.RuneSelf && unicode.IsLetter(r) && unicode.Is(unicode.Latin, r) {
			n++
		}
	}
	return n
}

// languageConsistent reports whether a user-facing reply reads like the same
// language as the user request. For non-Latin scripts the comparison is the
// dominant script. Between two Latin-script texts the signal is accented
// letters: English has none, so an accent on one side and none on the other
// marks a switch. Undetectable text counts as consistent, so the guard only
// acts on confident evidence and never on guesses; an accented filename quoted
// in an English request may still trigger one wasted corrective call, which
// the acceptance check keeps harmless.
func languageConsistent(userText, reply string) bool {
	userScript, replyScript := scriptLanguage(userText), scriptLanguage(reply)
	if userScript != "" || replyScript != "" {
		return userScript != "" && userScript == replyScript
	}
	return (accentedLatinLetters(userText) > 0) == (accentedLatinLetters(reply) > 0)
}

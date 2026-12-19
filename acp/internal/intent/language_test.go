// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// scriptLLM answers each CallTool with the next scripted call, so tests can
// stage a parse reply followed by the corrective translation reply.
type scriptLLM struct {
	calls []ToolCall
	errs  map[int]error
	n     int
	reqs  []LLMRequest
}

func (s *scriptLLM) CallTool(_ context.Context, req LLMRequest) (ToolCall, error) {
	i := s.n
	s.n++
	s.reqs = append(s.reqs, req)
	if err := s.errs[i]; err != nil {
		return ToolCall{}, err
	}
	if i >= len(s.calls) {
		return ToolCall{}, errors.New("script exhausted")
	}
	return s.calls[i], nil
}

// The language fixtures below carry non-English text on purpose; each such
// line is exempted with the repository's allow-non-english marker.

func TestLanguageConsistent(t *testing.T) {
	for _, tc := range []struct {
		name            string
		userText, reply string
		want            bool
	}{
		{"english pair", "please review my changes", "Which scope should I review?", true},
		{"english request, finnish reply", "what does desk_example.py check? does it cover calculate(3, [-1])?", "Voitko tarkentaa, mitä tarkoitat? Haluatko skannata koko projektin?", false}, // allow-non-english: language-guard fixtures
		{"english request, german reply", "review my latest changes", "Möchten Sie den gesamten Änderungssatz prüfen?", false},                                                                 // allow-non-english: language-guard fixtures
		{"german request, english reply", "Prüfe die letzten Änderungen", "Which changes should I review?", false},                                                                             // allow-non-english: language-guard fixtures
		{"german pair", "Prüfe die letzten Änderungen", "Welche Änderungen soll ich prüfen?", true},                                                                                            // allow-non-english: language-guard fixtures
		{"chinese pair", "评审最新提交", "要评审哪一个提交？", true},                                                                                                                                          // allow-non-english: language-guard fixtures
		{"chinese request, english reply", "评审最新提交", "Which commit should I review?", false},                                                                                                   // allow-non-english: language-guard fixtures
		{"english request, chinese reply", "review the latest commit", "要评审哪一个提交？", false},                                                                                                     // allow-non-english: language-guard fixtures
		{"japanese pair", "コミットをレビューして", "どのコミットですか？", true},                                                                                                                                   // allow-non-english: language-guard fixtures
		{"russian pair", "проверь последний коммит", "Какой коммит мне проверить?", true},                                                                                                      // allow-non-english: language-guard fixtures
		{"russian request, english reply", "проверь последний коммит", "Which commit should I review?", false},                                                                                 // allow-non-english: language-guard fixtures
		{"greek pair", "έλεγξε την τελευταία υποβολή", "Ποια υποβολή θέλεις να ελέγξω;", true},                                                                                                 // allow-non-english: language-guard fixtures
		{"unclassifiable ascii pair", "scan the repo", "Whole root or selected paths?", true},
		{"english request, accented filename in reply", "why does the scan fail", "The scan skipped café.py; pick a scope.", false}, // allow-non-english: language-guard fixtures
		{"empty reply", "review my changes", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := languageConsistent(tc.userText, tc.reply); got != tc.want {
				t.Fatalf("languageConsistent(%q, %q) = %v, want %v", tc.userText, tc.reply, got, tc.want)
			}
		})
	}
}

func TestScriptLanguage(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       string
	}{
		{"pure ascii", "review desk_example.py with calculate(3, [-1])", ""},
		{"single han letter", " 好", ""},                                      // allow-non-english: language-guard fixtures
		{"han pair", "评审哪个", "zh"},                                           // allow-non-english: language-guard fixtures
		{"han dominant over ascii path", "评审 internal/agent 的最新改动", "zh"},    // allow-non-english: language-guard fixtures
		{"kana beats han on tie", "コミットを审查", "ja"},                           // allow-non-english: language-guard fixtures
		{"cyrillic", "проверка коммита", "ru"},                               // allow-non-english: language-guard fixtures
		{"greek", "έλεγχος υποβολής", "el"},                                  // allow-non-english: language-guard fixtures
		{"hangul", "커밋을 검토", "ko"},                                           // allow-non-english: language-guard fixtures
		{"accented latin is not a script", "Prüfe die Änderungen bitte", ""}, // allow-non-english: language-guard fixtures
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := scriptLanguage(tc.text); got != tc.want {
				t.Fatalf("scriptLanguage(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

// finnishClarify is a drifting-model reply: an English request answered with
// a Finnish clarification.
func finnishClarify(t *testing.T) ToolCall {
	t.Helper()
	return intentCall(t, `{"action":"clarify","question":"Voitko tarkentaa, mitä tarkoitat? Haluatko skannata koko projektin vai tietyn tiedoston?","missing":["paths"]}`) // allow-non-english: language-guard fixture
}

func TestAlignLanguageTranslatesClarify(t *testing.T) {
	english := `{"action":"clarify","question":"Could you clarify what you mean? Should I scan the whole project or one file?","missing":["paths"]}`
	llm := &scriptLLM{calls: []ToolCall{finnishClarify(t), intentCall(t, english)}}
	p := newTestParser(llm, nil)
	input := "I named desk_example.py: what does it check, and does it cover calculate(3, [-1])?"
	r, err := p.Parse(context.Background(), input, NewState())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireClarify(t, r, "paths")
	if r.Clarify.Question != "Could you clarify what you mean? Should I scan the whole project or one file?" {
		t.Fatalf("question stayed in the wrong language: %q", r.Clarify.Question)
	}
	if llm.n != 2 {
		t.Fatalf("LLM calls = %d, want 2", llm.n)
	}
	fix := llm.reqs[1]
	if fix.System != translateSystemPrompt || fix.Tool.Name != submitIntentToolName {
		t.Fatal("corrective call does not use the translation prompt and tool schema")
	}
	if !strings.Contains(fix.User, input) || !strings.Contains(fix.User, `"question"`) {
		t.Fatalf("corrective request lacks the user request or the parsed arguments: %q", fix.User)
	}
}

func TestAlignLanguageTranslatesReject(t *testing.T) {
	reply := `{"action":"reject","reason":"this adapter only reviews; it does not edit code","hint":"Use /review for the whole change set, or stage nothing."}`
	llm := &scriptLLM{calls: []ToolCall{intentCall(t, reply), intentCall(t, `{"action":"reject","reason":"适配器只负责评审，不会修改代码","hint":"请使用 /review 评审整个改动集，或先不要暂存。"}`)}} // allow-non-english: language-guard fixtures
	p := newTestParser(llm, nil)
	r, err := p.Parse(context.Background(), "帮我修复这些问题", NewState()) // allow-non-english: language-guard fixtures
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireReject(t, r)
	if r.Reject.Reason != "适配器只负责评审，不会修改代码" { // allow-non-english: language-guard fixtures
		t.Fatalf("reason not translated: %q", r.Reject.Reason)
	}
	if r.Reject.Hint != "请使用 /review 评审整个改动集，或先不要暂存。" { // allow-non-english: language-guard fixtures
		t.Fatalf("hint not translated: %q", r.Reject.Hint)
	}
}

func TestAlignLanguageKeepsOriginalWhenCorrectionFails(t *testing.T) {
	t.Run("corrective call errors", func(t *testing.T) {
		llm := &scriptLLM{calls: []ToolCall{finnishClarify(t)}, errs: map[int]error{1: errors.New("boom")}}
		p := newTestParser(llm, nil)
		r, err := p.Parse(context.Background(), "what does desk_example.py check?", NewState())
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if c := requireClarify(t, r); !strings.HasPrefix(c.Question, "Voitko tarkentaa") { // allow-non-english: language-guard fixture
			t.Fatalf("original question lost: %q", c.Question)
		}
	})
	t.Run("corrective call keeps the wrong language", func(t *testing.T) {
		llm := &scriptLLM{calls: []ToolCall{finnishClarify(t), finnishClarify(t)}}
		p := newTestParser(llm, nil)
		r, err := p.Parse(context.Background(), "what does desk_example.py check?", NewState())
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if c := requireClarify(t, r); !strings.HasPrefix(c.Question, "Voitko tarkentaa") { // allow-non-english: language-guard fixture
			t.Fatalf("original question lost: %q", c.Question)
		}
	})
	t.Run("corrective call changes the action", func(t *testing.T) {
		llm := &scriptLLM{calls: []ToolCall{finnishClarify(t), intentCall(t, workspaceCallJSON)}}
		p := newTestParser(llm, nil)
		r, err := p.Parse(context.Background(), "what does desk_example.py check?", NewState())
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if c := requireClarify(t, r); !strings.HasPrefix(c.Question, "Voitko tarkentaa") { // allow-non-english: language-guard fixture
			t.Fatalf("original question lost: %q", c.Question)
		}
	})
}

func TestAlignLanguageSkipsConsistentReplies(t *testing.T) {
	reply := `{"action":"clarify","question":"Which two refs should I compare?","missing":["from","to"],"review":{"type":"range"}}`
	llm := &scriptLLM{calls: []ToolCall{intentCall(t, reply)}}
	p := newTestParser(llm, nil)
	r, err := p.Parse(context.Background(), "compare two branches", NewState())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireClarify(t, r, "from", "to")
	if llm.n != 1 {
		t.Fatalf("LLM calls = %d, want 1", llm.n)
	}
}

func TestAlignLanguageTranslatesMixedLanguageReject(t *testing.T) {
	reply := `{"action":"reject","reason":"适配器只负责评审，不会修改代码","hint":"Use /review for the whole change set."}` // allow-non-english: language-guard fixtures
	fixed := `{"action":"reject","reason":"适配器只负责评审，不会修改代码","hint":"请使用 /review 评审整个改动集。"}`                  // allow-non-english: language-guard fixtures
	llm := &scriptLLM{calls: []ToolCall{intentCall(t, reply), intentCall(t, fixed)}}
	p := newTestParser(llm, nil)
	r, err := p.Parse(context.Background(), "帮我修复这些问题", NewState()) // allow-non-english: language-guard fixtures
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireReject(t, r)
	if r.Reject.Hint != "请使用 /review 评审整个改动集。" { // allow-non-english: language-guard fixtures
		t.Fatalf("drifted hint not translated even though the reason was already consistent: %q", r.Reject.Hint)
	}
	if r.Reject.Reason != "适配器只负责评审，不会修改代码" { // allow-non-english: language-guard fixtures
		t.Fatalf("consistent reason was altered: %q", r.Reject.Reason)
	}
	if llm.n != 2 {
		t.Fatalf("LLM calls = %d, want 2", llm.n)
	}
}

func TestAlignLanguageSkipsConsistentReject(t *testing.T) {
	reply := `{"action":"reject","reason":"适配器只负责评审，不会修改代码","hint":"请使用 /review 评审整个改动集。"}` // allow-non-english: language-guard fixtures
	llm := &scriptLLM{calls: []ToolCall{intentCall(t, reply)}}
	p := newTestParser(llm, nil)
	r, err := p.Parse(context.Background(), "帮我修复这些问题", NewState()) // allow-non-english: language-guard fixtures
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireReject(t, r)
	if r.Reject.Reason != "适配器只负责评审，不会修改代码" || r.Reject.Hint != "请使用 /review 评审整个改动集。" { // allow-non-english: language-guard fixtures
		t.Fatalf("consistent reject text was altered: %q / %q", r.Reject.Reason, r.Reject.Hint)
	}
	if llm.n != 1 {
		t.Fatalf("LLM calls = %d, want 1", llm.n)
	}
}

func TestAlignLanguageSkipsStructuredIntents(t *testing.T) {
	llm := &scriptLLM{calls: []ToolCall{intentCall(t, `{"action":"scan","scan":{"paths":["internal/agent"]}}`)}}
	p := newTestParser(llm, nil)
	r, err := p.Parse(context.Background(), "扫描 internal/agent 目录", NewState()) // allow-non-english: language-guard fixtures
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := []string{"scan", "--path", "internal/agent", "--format", "json", "--audience", "human", "--color", "never"}
	if got := requireIntent(t, r); !equalArgs(got, want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	if llm.n != 1 {
		t.Fatalf("LLM calls = %d, want 1", llm.n)
	}
}

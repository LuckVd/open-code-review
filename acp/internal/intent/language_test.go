// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"context"
	"strings"
	"testing"
)

// Non-ASCII test data is spelled with escapes so the source stays ASCII for
// scripts/verify-english-only.go.
var (
	enRequest  = "Should I review the last commit or the changes since it?"
	enQuestion = "Should I review the last commit or the changes since it?"
	zhQuestion = "\u6700\u540e\u4e00\u6b21\u63d0\u4ea4\u8fd8\u662f\u4e4b\u540e\u7684\u53d8\u66f4\uff1f"
	jaQuestion = "\u3069\u306e\u30b3\u30df\u30c3\u30c8\u3092\u30ec\u30d3\u30e5\u30fc\u3057\u307e\u3059\u304b\uff1f"
	koQuestion = "\uc5b4\ub5a4 \ucef4\ubc0f\uc744 \uac80\ud1a0\ud560\uae4c\uc694?"
	ruQuestion = "\u041a\u0430\u043a\u043e\u0439 \u043a\u043e\u043c\u043c\u0438\u0442 \u043f\u0440\u043e\u0432\u0435\u0440\u0438\u0442\u044c?"
	zhReason   = "\u8fd9\u4e2a\u8bf7\u6c42\u4e0d\u5728 OpenCodeReview \u7684\u5904\u7406\u8303\u56f4\u5185\uff0c\u65e0\u6cd5\u5904\u7406\u3002"
)

// scriptedLLM returns canned calls in order and records every request; the
// last response repeats once the script is exhausted.
type scriptedLLM struct {
	responses []ToolCall
	requests  []LLMRequest
}

func (f *scriptedLLM) CallTool(_ context.Context, req LLMRequest) (ToolCall, error) {
	f.requests = append(f.requests, req)
	i := len(f.requests) - 1
	if i >= len(f.responses) {
		i = len(f.responses) - 1
	}
	return f.responses[i], nil
}

func TestProseScript(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       script
	}{
		{"english prose", enRequest, scriptLatin},
		{"chinese prose", zhQuestion, scriptHan},
		{"japanese prose", jaQuestion, scriptKana},
		{"korean prose", koQuestion, scriptHangul},
		{"cyrillic prose", ruQuestion, scriptCyrillic},
		{"too short", "hi", ""},
		{"mixed without majority", "hello \u4f60\u597d\u4e16\u754c\u518d\u89c1", ""},
		{"paths and refs are code", "Review src/internal/parser.go and docs/README.md before HEAD~1", scriptLatin},
		{"chinese prose with a path", "\u5ba1\u67e5 src/internal/parser.go \u7684\u6539\u52a8\u5e76\u8bf4\u660e\u7406\u7531", scriptHan},
		{"options are code", "review HEAD~1 and --from main", scriptLatin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := proseScript(tc.text); got != tc.want {
				t.Fatalf("proseScript = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScriptMismatch(t *testing.T) {
	for _, tc := range []struct {
		name, request, response string
		want                    script
	}{
		{"english request, chinese question", enRequest, zhQuestion, scriptHan},
		{"english request, japanese question", enRequest, jaQuestion, scriptKana},
		{"matching scripts", enRequest, enQuestion, ""},
		{"chinese request, chinese question", zhQuestion, zhQuestion, ""},
		{"unknown request language", "hi", zhQuestion, ""},
		{"code tokens are not a language", enRequest, "Use /review --commit HEAD~1.", ""},
		{"quoted foreign path", enRequest, "Check src/\u4e2d\u6587\u76ee\u5f55 first", ""},
		{"foreign prose under english labels", enRequest, zhQuestion + " A. last commit B. changes since that commit", scriptHan},
		{"quoted branch names stay under the bar", zhQuestion, "\u8bf7\u5ba1\u67e5 main \u8fd8\u662f feature \u5206\u652f\uff1f", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := scriptMismatch(tc.request, tc.response); got != tc.want {
				t.Fatalf("scriptMismatch = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestScriptCorrectionText(t *testing.T) {
	correction := scriptCorrection(scriptHan, scriptLatin)
	for _, required := range []string{
		"Han characters", "the Latin script",
		"unless the user explicitly requested a different response language",
		"Keep schema keys, action values, missing slot names, CLI commands, flags, refs, and paths unchanged.",
	} {
		if !strings.Contains(correction, required) {
			t.Fatalf("correction missing %q: %s", required, correction)
		}
	}
}

func TestParseNaturalRetriesWrongScriptClarify(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
		intentCall(t, `{"action":"clarify","question":"`+enQuestion+`","missing":["commit"]}`),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if r.Kind != KindClarify || r.Clarify.Question != enQuestion || r.Clarify.Missing[0] != "commit" {
		t.Fatalf("clarify = %+v", r.Clarify)
	}
	if len(llm.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(llm.requests))
	}
	retry := llm.requests[1]
	if retry.System != systemPrompt {
		t.Fatal("retry must reuse the same system prompt")
	}
	for _, required := range []string{
		enRequest,
		"Your previous response wrote the user-facing text in Han characters",
		"the Latin script",
		"unless the user explicitly requested a different response language",
	} {
		if !strings.Contains(retry.User, required) {
			t.Fatalf("retry prompt missing %q: %s", required, retry.User)
		}
	}
	if strings.Contains(retry.User, zhQuestion) {
		t.Fatal("retry prompt must not echo the rejected answer")
	}
}

func TestParseNaturalRetriesWrongScriptRejectReason(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, `{"action":"reject","reason":"`+zhReason+`","hint":"\u8bf7\u4f7f\u7528 /review \u6216 /scan\u3002"}`),
		intentCall(t, `{"action":"reject","reason":"That request is out of scope.","hint":"Use /review or /scan."}`),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if r.Kind != KindReject || r.Reject.Reason != "That request is out of scope." {
		t.Fatalf("reject = %+v", r.Reject)
	}
	if len(llm.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(llm.requests))
	}
}

func TestParseNaturalSkipsRetryWhenScriptsMatch(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, `{"action":"clarify","question":"`+enQuestion+`","missing":["commit"]}`),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
	if err != nil || r.Kind != KindClarify || r.Clarify.Question != enQuestion {
		t.Fatalf("clarify = %+v, %v", r, err)
	}
	if len(llm.requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(llm.requests))
	}
}

func TestParseNaturalSkipsRetryForIntentWithoutUserFacingText(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, workspaceCallJSON),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireIntent(t, r)
	if len(llm.requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(llm.requests))
	}
}

func TestParseNaturalSkipsRetryWhenRequestLanguageUnknown(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), "ok", NewState())
	if err != nil || r.Kind != KindClarify || r.Clarify.Question != zhQuestion {
		t.Fatalf("clarify = %+v, %v", r, err)
	}
	if len(llm.requests) != 1 {
		t.Fatalf("LLM calls = %d, want 1", len(llm.requests))
	}
}

func TestParseNaturalKeepsFirstResponseWhenRetryStillMismatches(t *testing.T) {
	llm := &scriptedLLM{responses: []ToolCall{
		intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
		intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
	}}
	r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
	if err != nil || r.Kind != KindClarify || r.Clarify.Question != zhQuestion {
		t.Fatalf("clarify = %+v, %v", r, err)
	}
	if len(llm.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(llm.requests))
	}
}

// TestParseNaturalKeepsFirstResponseWhenRetryIsUnusable covers retries that
// decode cleanly but carry a payload applyRaw would reject: an empty or blank
// question or reason, an unknown action, a missing review or scan object, or
// an unknown review type. Letting such a retry replace the first response
// would trade a usable (wrong-language) answer for a plain rejection, so the
// retry must lose and the first response stands.
func TestParseNaturalKeepsFirstResponseWhenRetryIsUnusable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		retry string
	}{
		{"empty question", `{"action":"clarify","question":""}`},
		{"blank question", `{"action":"clarify","question":"   "}`},
		{"empty reason", `{"action":"reject","reason":""}`},
		{"blank reason", `{"action":"reject","reason":"\t \n"}`},
		{"unknown action", `{"action":"dance"}`},
		{"review without object", `{"action":"review"}`},
		{"scan without object", `{"action":"scan"}`},
		{"unknown review type", `{"action":"review","review":{"type":"sideways"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm := &scriptedLLM{responses: []ToolCall{
				intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
				intentCall(t, tc.retry),
			}}
			r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
			if err != nil || r.Kind != KindClarify || r.Clarify.Question != zhQuestion ||
				len(r.Clarify.Missing) != 1 || r.Clarify.Missing[0] != "commit" {
				t.Fatalf("result = %+v, err = %v; want the first clarify kept", r, err)
			}
			if len(llm.requests) != 2 {
				t.Fatalf("LLM calls = %d, want 2", len(llm.requests))
			}
		})
	}
}

func TestParseNaturalKeepsFirstResponseWhenRetryFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		retry ToolCall
	}{
		{"malformed retry", ToolCall{Name: submitIntentToolName, Arguments: []byte("not json")}},
		{"unexpected tool", ToolCall{Name: "other", Arguments: []byte(`{}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm := &scriptedLLM{responses: []ToolCall{
				intentCall(t, `{"action":"clarify","question":"`+zhQuestion+`","missing":["commit"]}`),
				tc.retry,
			}}
			r, err := newTestParser(llm, nil).Parse(context.Background(), enRequest, NewState())
			if err != nil || r.Kind != KindClarify || r.Clarify.Question != zhQuestion {
				t.Fatalf("clarify = %+v, %v", r, err)
			}
			if len(llm.requests) != 2 {
				t.Fatalf("LLM calls = %d, want 2", len(llm.requests))
			}
		})
	}
}

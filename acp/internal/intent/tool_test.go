// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSubmitIntentToolSchema(t *testing.T) {
	tool := SubmitIntentTool()
	if tool.Name != submitIntentToolName || tool.Description == "" {
		t.Fatalf("tool = %+v", tool)
	}
	var schema struct {
		Type       string                     `json:"type"`
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	want := map[string]bool{
		"action": true, "review": true, "scan": true, "extra": true,
		"question": true, "missing": true, "reason": true, "hint": true,
	}
	if len(schema.Properties) != len(want) {
		t.Fatalf("properties = %v, want exactly the allowed set", schema.Properties)
	}
	for k := range schema.Properties {
		if !want[k] {
			t.Fatalf("schema exposes unexpected property %q", k)
		}
	}
	// No adapter-owned or infrastructure flag is expressible.
	for _, forbidden := range []string{"format", "audience", "color", "output", "repo", "rule", "model", "provider", "ocr_binary", "binary", "staged", "resume"} {
		if _, ok := schema.Properties[forbidden]; ok {
			t.Fatalf("schema exposes forbidden property %q", forbidden)
		}
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Fatalf("required = %v, want [action]", schema.Required)
	}
}

func TestBuildUserPromptWithoutState(t *testing.T) {
	if got := buildUserPrompt("hello", nil); got != "User request:\nhello" {
		t.Fatalf("prompt = %q", got)
	}
}

func TestBuildUserPromptIncludesLastRun(t *testing.T) {
	st := NewState()
	st.SetLast(&Last{Action: "scan", Findings: []string{"desk_example.py"}})
	got := buildUserPrompt("does the example check one frame?", st)
	for _, want := range []string{"does the example check one frame?", "Previous completed run", "desk_example.py", "repeat that operation"} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt missing %q: %q", want, got)
		}
	}
	// A pending clarification keeps the previous-run context too: answering
	// the clarify must not lose what the session already ran.
	st.setPending(&Pending{Action: "review", From: "main", Missing: []string{"to"}})
	got = buildUserPrompt("feature", st)
	for _, want := range []string{"Unfinished request", "Merge the new request", "Previous completed run", "repeat that operation"} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt with pending missing %q: %q", want, got)
		}
	}
}

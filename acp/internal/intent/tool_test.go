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

func TestBuildUserPromptIncludesDelivered(t *testing.T) {
	st := NewState()
	st.SetDelivered(&Delivered{Action: "scan", Targets: []string{"points.py"}, Status: "complete", Findings: 3})
	got := buildUserPrompt("read desk_example.py and see whether it checks that case", st)
	if !strings.Contains(got, "Previous turn's delivered result") || !strings.Contains(got, `"targets":["points.py"]`) {
		t.Fatalf("prompt lacks delivered summary: %q", got)
	}
	if strings.Contains(got, "Unfinished request") {
		t.Fatalf("prompt leaked a pending block without pending state: %q", got)
	}

	st.setPending(&Pending{Action: "scan", Paths: []string{"a.go"}, Missing: []string{"path"}})
	got = buildUserPrompt("the scan one", st)
	if !strings.Contains(got, "Unfinished request") || !strings.Contains(got, "Previous turn's delivered result") {
		t.Fatalf("prompt lacks pending or delivered context: %q", got)
	}

	st.SetDelivered(nil)
	if got := buildUserPrompt("hello", st); strings.Contains(got, "Previous turn") {
		t.Fatalf("prompt kept a cleared delivered summary: %q", got)
	}
}

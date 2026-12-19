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

func TestSystemPromptRoutesFileQuestionsToScan(t *testing.T) {
	for _, required := range []string{
		"A question about one named file's content or behavior",
		"never fall back to it for a question",
		`{"action":"scan","scan":{"paths":["desk_example.py"]}}`,
		"/scan desk_example.py",
		"A question that names no file and no change set is out of scope",
	} {
		if !strings.Contains(systemPrompt, required) {
			t.Errorf("system prompt missing file-question routing rule %q", required)
		}
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(SubmitIntentTool().Parameters, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	var scan struct {
		Properties struct {
			Paths struct {
				Description string `json:"description"`
			} `json:"paths"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema.Properties["scan"], &scan); err != nil {
		t.Fatalf("scan schema is not valid JSON: %v", err)
	}
	const want = "A question about a named file's content is answered by scanning that file"
	if !strings.Contains(scan.Properties.Paths.Description, want) {
		t.Fatalf("scan.paths description missing %q", want)
	}
}

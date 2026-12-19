// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"context"
	"strings"
	"testing"
)

// Guidance that suggests a slash command must suggest one the parser accepts:
// the suggested command is the user's next action, and a form the parser
// rejects (a positional argument lands in extra and fails flag validation)
// turns the hint into a dead end. Regression: the skip guidance once printed
// "/scan <paths>", which the parser rejects with "flag not allowed".
func TestGuidanceCommandFormsParse(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "scan with --path",
			in:   "/scan --path desk_example.py",
			want: []string{"scan", "--path", "desk_example.py", "--format", "json", "--audience", "human", "--color", "never"},
		},
		{
			name: "scan with --path placeholder",
			in:   "/scan --path <paths>",
			want: []string{"scan", "--path", "<paths>", "--format", "json", "--audience", "human", "--color", "never"},
		},
		{
			name: "review commit",
			in:   "/review --commit HEAD",
			want: []string{"review", "--commit", "HEAD", "--format", "json", "--audience", "human", "--color", "never"},
		},
		{
			name: "review commit placeholder",
			in:   "/review --commit <ref>",
			want: []string{"review", "--commit", "<ref>", "--format", "json", "--audience", "human", "--color", "never"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llm := &fakeLLM{call: intentCall(t, workspaceCallJSON)}
			p := newTestParser(llm, nil)
			r, err := p.Parse(context.Background(), tt.in, NewState())
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := requireIntent(t, r); !equalArgs(got, tt.want) {
				t.Fatalf("argv = %v, want %v", got, tt.want)
			}
			if llm.calls != 0 {
				t.Fatalf("slash command called the LLM %d times", llm.calls)
			}
		})
	}
}

// The instruction text is user-facing guidance: it must spell the /scan flag
// form the parser accepts and must not carry the positional forms the parser
// rejects, so a wording change cannot reintroduce an unusable command.
func TestGuidanceScanUsageUsesFlagForm(t *testing.T) {
	for _, invalid := range []string{"/scan <paths>", "/scan desk_example.py"} {
		if strings.Contains(systemPrompt, invalid) {
			t.Errorf("system prompt suggests %q, which the parser rejects as a positional argument", invalid)
		}
	}
	for _, valid := range []string{"/scan --path <paths>", "/scan --path desk_example.py", "/review --commit <ref>"} {
		if !strings.Contains(systemPrompt, valid) {
			t.Errorf("system prompt missing executable guidance %q", valid)
		}
	}
}

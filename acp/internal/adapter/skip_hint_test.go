// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package adapter

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/open-code-review/acp/internal/contract"
	"github.com/alibaba/open-code-review/acp/internal/orchestrator"
	acp "github.com/coder/acp-go-sdk"
)

// testGitDirWithCommit returns a repo whose HEAD resolves, for commands that
// validate a commit ref before the runner starts.
func testGitDirWithCommit(t *testing.T) string {
	t.Helper()
	dir := testGitDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-C", dir,
		"commit", "--allow-empty", "-m", "init")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	return dir
}

// A workspace review that skips must not end as a bare "no items were
// selected": a follow-up question can parse as a workspace review and skip —
// on a clean tree, when no supported files changed, or when filtering leaves
// nothing selectable — so the final message must point at the ways to target
// committed work. Targeted reviews keep the bare skip message.
func TestPromptSkippedWorkspaceReviewSuggestsTargets(t *testing.T) {
	skipped := &orchestrator.Result{Review: &contract.ReviewResult{
		Status:  contract.StatusSkipped,
		Message: "Review skipped: no items were selected.",
	}}
	tests := []struct {
		name    string
		command string
		result  *orchestrator.Result
		want    []string
		absent  []string
	}{
		{
			name:    "workspace skip carries guidance",
			command: "/review",
			result:  skipped,
			want:    []string{"no items were selected", "no reviewable items", "/review --commit <ref>", "/scan --path <paths>"},
			absent:  []string{"change set is empty"},
		},
		{
			name:    "commit skip stays bare",
			command: "/review --commit HEAD",
			result:  skipped,
			want:    []string{"no items were selected"},
			absent:  []string{"no reviewable items", "/review --commit <ref>", "/scan --path"},
		},
		{
			name:    "successful workspace review stays bare",
			command: "/review",
			result:  &orchestrator.Result{Review: &contract.ReviewResult{Status: contract.StatusSuccess}},
			want:    []string{"Complete"},
			absent:  []string{"no reviewable items", "/scan --path"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := progressRunner(func(context.Context, orchestrator.Request) (<-chan orchestrator.Event, <-chan orchestrator.Outcome) {
				events := make(chan orchestrator.Event)
				close(events)
				outcomes := make(chan orchestrator.Outcome, 1)
				outcomes <- orchestrator.Outcome{Kind: orchestrator.OutcomeCompleted, Result: tc.result}
				close(outcomes)
				return events, outcomes
			})
			a := NewAgent("ocr", runner)
			var final strings.Builder
			a.SetAgentConnection(progressSink(func(_ context.Context, n acp.SessionNotification) error {
				if chat := n.Update.AgentMessageChunk; chat != nil {
					final.WriteString(chat.Content.Text.Text)
				}
				return nil
			}))
			s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: testGitDirWithCommit(t)})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(tc.command)}})
			if err != nil || resp.StopReason != acp.StopReasonEndTurn {
				t.Fatalf("prompt response = %+v, %v", resp, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(final.String(), want) {
					t.Errorf("final message missing %q:\n%s", want, final.String())
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(final.String(), absent) {
					t.Errorf("final message unexpectedly contains %q:\n%s", absent, final.String())
				}
			}
		})
	}
}

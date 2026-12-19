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

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/open-code-review/acp/internal/adapter/presentation"
	"github.com/alibaba/open-code-review/acp/internal/contract"
	"github.com/alibaba/open-code-review/acp/internal/orchestrator"
)

func skippedReviewOutcome(events <-chan orchestrator.Event) func(context.Context, orchestrator.Request) (<-chan orchestrator.Event, <-chan orchestrator.Outcome) {
	return func(context.Context, orchestrator.Request) (<-chan orchestrator.Event, <-chan orchestrator.Outcome) {
		outcomes := make(chan orchestrator.Outcome, 1)
		outcomes <- orchestrator.Outcome{Kind: orchestrator.OutcomeCompleted, Result: &orchestrator.Result{
			Review: &contract.ReviewResult{Status: contract.StatusSkipped, Message: "No supported files changed."},
		}}
		close(outcomes)
		return events, outcomes
	}
}

// promptSkippedReview sends promptText in the Git repository at root and
// returns the agent message chunks emitted for the turn. The stub runner
// behind it always answers with a skipped review result.
func promptSkippedReview(t *testing.T, root, promptText string) string {
	t.Helper()
	events := make(chan orchestrator.Event)
	close(events)
	agent := NewAgent("ocr", progressRunner(skippedReviewOutcome(events)))
	recorder := &findingRecorder{}
	agent.SetAgentConnection(recorder)
	session, err := agent.NewSession(context.Background(), acp.NewSessionRequest{Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	response, err := agent.Prompt(context.Background(), acp.PromptRequest{SessionId: session.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(promptText)}})
	if err != nil || response.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("prompt response = %+v, %v", response, err)
	}
	var body strings.Builder
	for _, notice := range recorder.updates {
		if message := notice.Update.AgentMessageChunk; message != nil {
			body.WriteString(message.Content.Text.Text)
		}
	}
	return body.String()
}

// A skipped workspace review on a repository without pending changes gains the
// guidance that names the operations which review committed work or whole
// files; the same skipped report on a dirty repository stays untouched.
func TestSkippedWorkspaceReviewGuidance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dirty    bool
		wantHint bool
	}{
		{"clean repository", false, true},
		{"untracked file pending", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testGitDir(t)
			if tc.dirty {
				if err := os.WriteFile(filepath.Join(root, "pending.go"), []byte("package pending\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			text := promptSkippedReview(t, root, "/review")
			if !strings.Contains(text, "Skipped") || !strings.Contains(text, "No supported files changed.") {
				t.Fatalf("skipped report missing: %s", text)
			}
			if got := strings.Contains(text, presentation.NoPendingChangesGuidance); got != tc.wantHint {
				t.Fatalf("guidance present = %v, want %v: %s", got, tc.wantHint, text)
			}
		})
	}
}

// committedGitDir returns a clean Git repository on branch main holding one
// empty commit, plus a feature branch at the same commit, so refs like HEAD,
// main and feature resolve for commit and range review prompts.
func committedGitDir(t *testing.T) string {
	t.Helper()
	root := testGitDir(t)
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("checkout", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "init")
	run("branch", "feature")
	return root
}

// A skipped commit or range review never gains the workspace guidance: the
// user just asked for committed work, so a "no uncommitted changes" hint
// would contradict the request even on a clean checkout.
func TestSkippedCommitAndRangeReviewOmitWorkspaceGuidance(t *testing.T) {
	for _, promptText := range []string{"/review --commit HEAD", "/review --from main --to feature"} {
		t.Run(promptText, func(t *testing.T) {
			root := committedGitDir(t)
			text := promptSkippedReview(t, root, promptText)
			if !strings.Contains(text, "Skipped") || !strings.Contains(text, "No supported files changed.") {
				t.Fatalf("skipped report missing: %s", text)
			}
			if strings.Contains(text, presentation.NoPendingChangesGuidance) {
				t.Fatalf("workspace guidance leaked into skipped %s report: %s", promptText, text)
			}
		})
	}
}

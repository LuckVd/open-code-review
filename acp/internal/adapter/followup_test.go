// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/open-code-review/acp/internal/contract"
	"github.com/alibaba/open-code-review/acp/internal/intent"
	"github.com/alibaba/open-code-review/acp/internal/orchestrator"
	acp "github.com/coder/acp-go-sdk"
)

// scriptedLLM answers every parse request with one canned submit_intent call.
// Every test in this file therefore verifies the prompt content and the argv
// chain for a scripted parse decision, not what a real model would decide;
// real-LLM parsing is only exercised by the environment-conditional
// OCR_ACP_REAL_LLM integration tests, which stay skipped here.
type scriptedLLM struct {
	raw     string
	lastReq intent.LLMRequest
	calls   int
}

func (l *scriptedLLM) CallTool(_ context.Context, req intent.LLMRequest) (intent.ToolCall, error) {
	l.calls++
	l.lastReq = req
	return intent.ToolCall{Name: intent.SubmitIntentTool().Name, Arguments: []byte(l.raw)}, nil
}

// completedScanOutcome builds one completed outcome carrying a scan result.
func completedScanOutcome(comments []contract.Comment) orchestrator.Outcome {
	return orchestrator.Outcome{
		Kind:   orchestrator.OutcomeCompleted,
		Result: &orchestrator.Result{Scan: &contract.ScanResult{Status: "success", Comments: comments}},
	}
}

// scriptedScanRunner returns a runner that records argv and answers with the
// given outcome.
func scriptedScanRunner(outcome orchestrator.Outcome, gotArgs *[][]string) progressRunner {
	return progressRunner(func(_ context.Context, req orchestrator.Request) (<-chan orchestrator.Event, <-chan orchestrator.Outcome) {
		if gotArgs != nil {
			*gotArgs = append(*gotArgs, req.Args)
		}
		events := make(chan orchestrator.Event)
		close(events)
		outcomes := make(chan orchestrator.Outcome, 1)
		outcomes <- outcome
		close(outcomes)
		return events, outcomes
	})
}

// TestFollowUpAfterScanRescansSameScope reproduces the reported conditions of
// #2340: the scanner flagged calculate(18, 18) in another file and only read
// desk_example.py, so the recorded history carries no finding for the file the
// follow-up asks about. With a scripted repeat-scan decision, the parser prompt
// must carry the previous run and the follow-up must reach the CLI as a rescan
// of the same (whole-root) scope instead of a workspace review of unrelated
// changes. Whether a real model repeats the scope is guided by the parser
// system prompt and is not verified here.
func TestFollowUpAfterScanRescansSameScope(t *testing.T) {
	root := testGitDir(t)
	if err := os.WriteFile(filepath.Join(root, "desk_example.py"), []byte("print(calculate(18, 18))\n"), 0600); err != nil {
		t.Fatal(err)
	}
	comments := []contract.Comment{
		{Path: "pricing.py", StartLine: 2, EndLine: 2, Severity: "high", Content: "calculate(18, 18) returns zero"},
		{Path: "pricing.py", StartLine: 5, EndLine: 5, Severity: "low", Content: "second finding on the same file"},
	}

	var gotArgs [][]string
	llm := &scriptedLLM{raw: `{"action":"scan","scan":{}}`}
	runner := scriptedScanRunner(completedScanOutcome(comments), &gotArgs)
	a := NewAgent("ocr", runner, intent.NewParser(llm, nil))
	a.SetAgentConnection(&noticeRecorder{})
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: root})
	if err != nil {
		t.Fatal(err)
	}

	if resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("/scan")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("scan prompt = %+v, %v", resp, err)
	}
	last := a.sessions[s.SessionId].state.Last()
	if last == nil || last.Action != "scan" {
		t.Fatalf("completed scan did not record follow-up context: %+v", last)
	}
	if len(last.Paths) != 0 {
		t.Fatalf("whole-root scan recorded paths %v, want empty (whole root)", last.Paths)
	}
	if want := "pricing.py"; strings.Join(last.Findings, ",") != want {
		t.Fatalf("findings = %v, want %v (deduplicated)", last.Findings, want)
	}

	if resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("does the example check for one frame and does it try calculate(2, 5)?")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("follow-up prompt = %+v, %v", resp, err)
	}
	if llm.calls != 1 {
		t.Fatalf("follow-up did not reach the parser LLM: calls=%d", llm.calls)
	}
	for _, want := range []string{"Previous completed run in this session", "pricing.py"} {
		if !strings.Contains(llm.lastReq.User, want) {
			t.Fatalf("follow-up prompt missing %q: %q", want, llm.lastReq.User)
		}
	}
	if len(gotArgs) != 2 {
		t.Fatalf("runner ran %d times, want 2", len(gotArgs))
	}
	// The scripted repeat-scan decision must arrive as a rescan of the same
	// whole-root scope, not as a review of the workspace.
	want := []string{"scan", "--format", "json", "--audience", "human", "--color", "never"}
	if strings.Join(gotArgs[1], " ") != strings.Join(want, " ") {
		t.Fatalf("follow-up argv = %v, want %v", gotArgs[1], want)
	}
}

// TestFollowUpAfterScanNarrowsToNamedFindingFile verifies the argv chain for
// the narrowing decision the parser system prompt instructs when the asked
// about file is among the recorded findings of the previous run: with a
// scripted narrowed-scan decision, the prompt must name that file and the
// follow-up must arrive as scan --path <file>. The scripted parse proves the
// plumbing only; real-LLM parsing is not verified by this test.
func TestFollowUpAfterScanNarrowsToNamedFindingFile(t *testing.T) {
	root := testGitDir(t)
	if err := os.WriteFile(filepath.Join(root, "desk_example.py"), []byte("print(calculate(18, 18))\n"), 0600); err != nil {
		t.Fatal(err)
	}
	comments := []contract.Comment{
		{Path: "pricing.py", StartLine: 2, EndLine: 2, Severity: "high", Content: "calculate(18, 18) returns zero"},
		{Path: "desk_example.py", StartLine: 1, EndLine: 1, Severity: "low", Content: "example prints one frame result"},
	}

	var gotArgs [][]string
	llm := &scriptedLLM{raw: `{"action":"scan","scan":{"paths":["desk_example.py"]}}`}
	runner := scriptedScanRunner(completedScanOutcome(comments), &gotArgs)
	a := NewAgent("ocr", runner, intent.NewParser(llm, nil))
	a.SetAgentConnection(&noticeRecorder{})
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: root})
	if err != nil {
		t.Fatal(err)
	}

	if resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("/scan")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("scan prompt = %+v, %v", resp, err)
	}
	last := a.sessions[s.SessionId].state.Last()
	if last == nil || last.Action != "scan" {
		t.Fatalf("completed scan did not record follow-up context: %+v", last)
	}
	if want := []string{"pricing.py", "desk_example.py"}; strings.Join(last.Findings, ",") != strings.Join(want, ",") {
		t.Fatalf("findings = %v, want %v (deduplicated)", last.Findings, want)
	}

	if resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("does the example check for one frame and does it try calculate(2, 5)?")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("follow-up prompt = %+v, %v", resp, err)
	}
	if llm.calls != 1 {
		t.Fatalf("follow-up did not reach the parser LLM: calls=%d", llm.calls)
	}
	for _, want := range []string{"Previous completed run in this session", "desk_example.py"} {
		if !strings.Contains(llm.lastReq.User, want) {
			t.Fatalf("follow-up prompt missing %q: %q", want, llm.lastReq.User)
		}
	}
	if len(gotArgs) != 2 {
		t.Fatalf("runner ran %d times, want 2", len(gotArgs))
	}
	want := []string{"scan", "--path", "desk_example.py", "--format", "json", "--audience", "human", "--color", "never"}
	if strings.Join(gotArgs[1], " ") != strings.Join(want, " ") {
		t.Fatalf("follow-up argv = %v, want %v", gotArgs[1], want)
	}
}

// TestFailedOutcomeWithResultDoesNotRecordLast pins the history condition: a
// failed run can still carry a decoded result (non-zero exit with parseable
// stdout), and recording it would mislabel it as the previous completed run
// and overwrite the last successful history.
func TestFailedOutcomeWithResultDoesNotRecordLast(t *testing.T) {
	root := testGitDir(t)
	failed := orchestrator.Outcome{
		Kind:     orchestrator.OutcomeFailed,
		ExitCode: 1,
		Err:      errors.New("OCR exited with code 1: exit status 1"),
		Result: &orchestrator.Result{Scan: &contract.ScanResult{Status: "success", Comments: []contract.Comment{
			{Path: "pricing.py", StartLine: 2, EndLine: 2, Severity: "high", Content: "calculate(18, 18) returns zero"},
		}}},
	}
	runner := scriptedScanRunner(failed, nil)
	a := NewAgent("ocr", runner)
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("/scan")}}); err == nil {
		t.Fatal("failed outcome did not surface an error")
	}
	if last := a.sessions[s.SessionId].state.Last(); last != nil {
		t.Fatalf("failed run recorded as previous completed run: %+v", last)
	}
}

// TestCancelKeepsLastRunHistory pins the teardown split: cancelling the active
// turn drops a pending clarification but keeps the completed-run history.
func TestCancelKeepsLastRunHistory(t *testing.T) {
	root := testGitDir(t)
	runner := scriptedScanRunner(completedScanOutcome(nil), nil)
	a := NewAgent("ocr", runner)
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("/scan")}}); err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("scan prompt = %+v, %v", resp, err)
	}
	if err := a.Cancel(context.Background(), acp.CancelNotification{SessionId: s.SessionId}); err != nil {
		t.Fatal(err)
	}
	st := a.sessions[s.SessionId].state
	if st.Pending() != nil {
		t.Fatalf("cancel kept pending: %+v", st.Pending())
	}
	if st.Last() == nil {
		t.Fatal("cancel dropped the completed-run history")
	}
}

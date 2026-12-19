// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alibaba/open-code-review/acp/internal/contract"
	"github.com/alibaba/open-code-review/acp/internal/intent"
	"github.com/alibaba/open-code-review/acp/internal/orchestrator"
	acp "github.com/coder/acp-go-sdk"
)

func TestRejectedGuidancePreservesTerminalFailures(t *testing.T) {
	a := NewAgent("ocr", &captureRunner{})
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	resp, err := a.sendRejection(cancelled, "s", "Use /review.")
	if err != nil || resp.StopReason != acp.StopReasonCancelled || resp.Meta != nil {
		t.Fatalf("cancellation overwritten: %+v, %v", resp, err)
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	resp, err = a.sendRejection(expired, "s", "Use /review.")
	ocr, _ := resp.Meta["ocr"].(map[string]any)
	if err != nil || ocr["kind"] != "timed_out" {
		t.Fatalf("timeout overwritten: %+v, %v", resp, err)
	}
	sink := &discoveryRecorder{err: context.Canceled}
	a.SetAgentConnection(sink)
	resp, err = a.sendRejection(context.Background(), "s", "Use /review.")
	if err != nil || resp.StopReason != acp.StopReasonCancelled || resp.Meta != nil {
		t.Fatalf("transport cancellation overwritten: %+v, %v", resp, err)
	}
	sink.err = errors.New("disconnected")
	if _, err = a.sendRejection(context.Background(), "s", "Use /review."); !errors.Is(err, sink.err) {
		t.Fatalf("send error lost: %v", err)
	}
}

type noticeRecorder struct {
	text    string
	expired bool
}

func (r *noticeRecorder) SessionUpdate(ctx context.Context, n acp.SessionNotification) error {
	r.expired = ctx.Err() != nil
	if n.Update.AgentMessageChunk != nil {
		r.text += n.Update.AgentMessageChunk.Content.Text.Text
	}
	return nil
}

func TestTimeoutHasVisibleNotice(t *testing.T) {
	a := NewAgent("ocr", fakeRunner{}, intent.NewParser(waitingParser{make(chan struct{})}, nil))
	a.TurnTimeout = 10 * time.Millisecond
	recorder := &noticeRecorder{}
	a.SetAgentConnection(recorder)
	s, _ := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir()})
	_, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("review please")}})
	if err != nil {
		t.Fatal(err)
	}
	if recorder.expired || !strings.Contains(recorder.text, "timed out") || !strings.Contains(recorder.text, "Retry") {
		t.Fatalf("notice: %+v", recorder)
	}
}

func TestSessionRejectsUnknownCommit(t *testing.T) {
	a := NewAgent("ocr", fakeRunner{})
	recorder := &noticeRecorder{}
	a.SetAgentConnection(recorder)
	s, _ := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir()})
	r, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("/review --commit missing-ref")}})
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != acp.StopReasonEndTurn || !strings.Contains(recorder.text, "could not resolve that ref") || a.sessions[s.SessionId].state.Pending() == nil {
		t.Fatalf("invalid repository ref accepted: %+v", r)
	}
}

// scriptedLLM records the user prompts it receives and returns one canned call.
type scriptedLLM struct {
	reqs []intent.LLMRequest
	call intent.ToolCall
}

func (l *scriptedLLM) CallTool(_ context.Context, req intent.LLMRequest) (intent.ToolCall, error) {
	l.reqs = append(l.reqs, req)
	return l.call, nil
}

type scriptedRunner struct {
	requests []orchestrator.Request
	outcome  orchestrator.Outcome
}

func (r *scriptedRunner) Run(ctx context.Context, request orchestrator.Request) (<-chan orchestrator.Event, <-chan orchestrator.Outcome) {
	r.requests = append(r.requests, request)
	e := make(chan orchestrator.Event)
	close(e)
	o := make(chan orchestrator.Outcome, 1)
	o <- r.outcome
	close(o)
	return e, o
}

func TestPromptRecordsLastRunForFollowUp(t *testing.T) {
	llm := &scriptedLLM{call: intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"scan","scan":{"paths":["dupes.py"]}}`)}}
	runner := &scriptedRunner{outcome: orchestrator.Outcome{
		Kind:   orchestrator.OutcomeCompleted,
		Result: &orchestrator.Result{Scan: &contract.ScanResult{Status: "complete", Comments: []contract.Comment{{Path: "dupes.py", Content: "duplicate badge"}}}},
	}}
	a := NewAgent("ocr", runner, intent.NewParser(llm, nil))
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("scan dupes.py")}}); err != nil {
		t.Fatal(err)
	}
	run := a.sessions[s.SessionId].state.LastRun()
	if run == nil || run.Operation != "scan" || run.Target != "dupes.py" || len(run.Paths) != 1 || run.Paths[0] != "dupes.py" {
		t.Fatalf("recorded last run = %+v", run)
	}
	// The follow-up prompt must carry the previous run into the parser request.
	llm.call = intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"reject","reason":"questions about scanned files are out of scope","hint":"Send /scan dupes.py to run it again."}`)}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("what does that file check?")}}); err != nil {
		t.Fatal(err)
	}
	if len(llm.reqs) != 2 {
		t.Fatalf("parser calls = %d, want 2", len(llm.reqs))
	}
	user := llm.reqs[1].User
	if !strings.Contains(user, "Previous completed run of this session") || !strings.Contains(user, "dupes.py") {
		t.Fatalf("follow-up prompt lost the last run: %q", user)
	}
}

// A clean scan produces no result comments; the covered paths still come
// from the parsed scan target so the follow-up prompt can name them and a
// "look at the same files again" request can map back to the original scan.
func TestCleanScanRecordsTargetPaths(t *testing.T) {
	llm := &scriptedLLM{call: intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"scan","scan":{"paths":["dupes.py"]}}`)}}
	runner := &scriptedRunner{outcome: orchestrator.Outcome{
		Kind:   orchestrator.OutcomeCompleted,
		Result: &orchestrator.Result{Scan: &contract.ScanResult{Status: "complete"}},
	}}
	a := NewAgent("ocr", runner, intent.NewParser(llm, nil))
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("scan dupes.py")}}); err != nil {
		t.Fatal(err)
	}
	run := a.sessions[s.SessionId].state.LastRun()
	if run == nil || run.Operation != "scan" || run.Target != "dupes.py" || len(run.Paths) != 1 || run.Paths[0] != "dupes.py" {
		t.Fatalf("clean scan recorded = %+v, want paths [dupes.py]", run)
	}
	llm.call = intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"scan","scan":{"paths":["dupes.py"]}}`)}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("look at the same files again")}}); err != nil {
		t.Fatal(err)
	}
	if len(llm.reqs) != 2 {
		t.Fatalf("parser calls = %d, want 2", len(llm.reqs))
	}
	user := llm.reqs[1].User
	if !strings.Contains(user, "Previous completed run of this session") || !strings.Contains(user, "dupes.py") {
		t.Fatalf("clean-scan follow-up prompt lost the target: %q", user)
	}
	if len(runner.requests) != 2 {
		t.Fatalf("runner calls = %d, want 2", len(runner.requests))
	}
	if argv := strings.Join(runner.requests[1].Args, " "); !strings.Contains(argv, "--path dupes.py") {
		t.Fatalf("follow-up scan argv = %v, want --path dupes.py", runner.requests[1].Args)
	}
}

// Regression: review result paths are relative to the Git root, but a
// follow-up scan runs in the session cwd. When the session cwd is a repo
// subdirectory, recording "sub/foo.go" verbatim would make the follow-up
// look for sub/sub/foo.go. Recorded paths must be re-expressed relative to
// the session cwd, and coverage outside the session cwd must not produce a
// /scan target the session could not run.
func TestLastRunPathsResolveAgainstSessionCwd(t *testing.T) {
	repo := testGitDir(t)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(sub, "foo.go"), filepath.Join(repo, "outside.go")} {
		if err := os.WriteFile(p, []byte("package sample\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	llm := &scriptedLLM{call: intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"review","review":{"type":"workspace"}}`)}}
	runner := &scriptedRunner{outcome: orchestrator.Outcome{
		Kind: orchestrator.OutcomeCompleted,
		Result: &orchestrator.Result{Review: &contract.ReviewResult{
			Status:   "complete",
			Comments: []contract.Comment{{Path: "sub/foo.go", Content: "duplicate badge"}},
			Manifest: &contract.Manifest{Coverage: &contract.Coverage{Selected: []contract.CoverageItem{{Path: "sub/foo.go"}, {Path: "outside.go"}}}},
		}},
	}}
	a := NewAgent("ocr", runner, intent.NewParser(llm, nil))
	s, err := a.NewSession(context.Background(), acp.NewSessionRequest{Cwd: sub})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("review the changes")}}); err != nil {
		t.Fatal(err)
	}
	run := a.sessions[s.SessionId].state.LastRun()
	if run == nil || run.Operation != "review" || len(run.Paths) != 1 || run.Paths[0] != "foo.go" {
		t.Fatalf("recorded last run = %+v, want paths [foo.go] relative to the session cwd", run)
	}
	llm.call = intent.ToolCall{Name: "submit_intent", Arguments: []byte(`{"action":"scan","scan":{"paths":["foo.go"]}}`)}
	if _, err := a.Prompt(context.Background(), acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("scan that file again")}}); err != nil {
		t.Fatal(err)
	}
	if len(llm.reqs) != 2 {
		t.Fatalf("parser calls = %d, want 2", len(llm.reqs))
	}
	user := llm.reqs[1].User
	if strings.Contains(user, "sub/foo.go") || !strings.Contains(user, `"foo.go"`) {
		t.Fatalf("follow-up prompt = %q, want the cwd-relative foo.go without sub/foo.go", user)
	}
	if len(runner.requests) != 2 {
		t.Fatalf("runner calls = %d, want 2", len(runner.requests))
	}
	if argv := strings.Join(runner.requests[1].Args, " "); !strings.Contains(argv, "--path foo.go") {
		t.Fatalf("follow-up scan argv = %v, want --path foo.go relative to the session cwd", runner.requests[1].Args)
	}
}

// Deduplication and the cap must run on cwd-relative paths, so Git-root
// duplicates collapse and out-of-cwd entries cannot consume the cap.
func TestRunCoveredPathsNormalizesBeforeDedupAndCap(t *testing.T) {
	root := "/repo"
	cwd := "/repo/sub"
	r := intent.Result{Scan: &contract.ScanIntent{Paths: []string{"foo.go"}}}
	o := &orchestrator.Result{Review: &contract.ReviewResult{
		Comments: []contract.Comment{
			{Path: "sub/foo.go"},
			{Path: "sub/foo.go"},
			{Path: "sub/two.go"},
		},
		Manifest: &contract.Manifest{Coverage: &contract.Coverage{Selected: []contract.CoverageItem{
			{Path: "sub/foo.go"},
			{Path: "outside.go"},
		}}},
	}}
	for i := 0; i < 25; i++ {
		o.Review.Comments = append(o.Review.Comments, contract.Comment{Path: fmt.Sprintf("sub/gen%02d.go", i)})
	}
	paths := runCoveredPaths(r, o, root, cwd)
	if len(paths) != 20 || paths[0] != "foo.go" || paths[1] != "two.go" || paths[2] != "gen00.go" {
		t.Fatalf("paths = %v, want 20 cwd-relative entries with foo.go and two.go first", paths)
	}
	for _, p := range paths {
		if p == "outside.go" || strings.HasPrefix(p, "sub/") {
			t.Fatalf("unnormalized or out-of-cwd path survived: %v", paths)
		}
	}
	r = intent.Result{Review: &contract.ReviewIntent{}}
	o = &orchestrator.Result{Review: &contract.ReviewResult{Comments: []contract.Comment{{Path: "elsewhere/x.go"}}}}
	if paths := runCoveredPaths(r, o, root, cwd); paths != nil {
		t.Fatalf("out-of-cwd review paths = %v, want none", paths)
	}
}

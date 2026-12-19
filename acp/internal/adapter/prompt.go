// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package adapter

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/open-code-review/acp/internal/adapter/presentation"
	"github.com/alibaba/open-code-review/acp/internal/adapter/workspace"
	"github.com/alibaba/open-code-review/acp/internal/contract"
	"github.com/alibaba/open-code-review/acp/internal/intent"
	"github.com/alibaba/open-code-review/acp/internal/orchestrator"
	acp "github.com/coder/acp-go-sdk"
)

func (a *Agent) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	s, task, e := a.beginTurn(ctx, p.SessionId)
	if e != nil {
		return acp.PromptResponse{}, e
	}
	defer a.endTurn(task, p.SessionId, s)
	text, paths, e := promptContent(s.cwd, p.Prompt)
	if e != nil {
		s.state.Clear()
		return a.sendRejection(task, p.SessionId, e.Error())
	}
	if len(paths) > 0 && strings.TrimSpace(text) == "" {
		s.state.Clear()
		return a.sendTerminal(task, p.SessionId, "Send /scan with these resources to scan the selected files.", acp.StopReasonEndTurn)
	}
	r, e := a.parser.WithRepo(intent.GitRepo{Dir: s.cwd}).Parse(task, text, s.state)
	if task.Err() != nil {
		if errors.Is(task.Err(), context.DeadlineExceeded) {
			return a.reportTimeout(ctx, p.SessionId)
		}
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	if e != nil {
		return a.sendRejection(task, p.SessionId, "Invalid scan or review options: "+e.Error())
	}
	if r.Kind == intent.KindClarify {
		return a.sendTerminal(task, p.SessionId, r.Clarify.Question, acp.StopReasonEndTurn)
	}
	if r.Kind == intent.KindReject {
		return a.sendRejection(task, p.SessionId, r.Reject.Reason+" "+r.Reject.Hint)
	}
	if len(paths) > 0 {
		if r.Scan == nil || len(r.Scan.Paths) > 0 {
			return a.sendRejection(task, p.SessionId, "Resource links select files only with /scan without --path. Remove the links for repository review or explicit --path scans.")
		}
		r.Scan.Paths = paths
	}
	var args []string
	if r.Review != nil {
		args, e = contract.BuildReviewArgs(r.Review)
	} else {
		args, e = contract.BuildScanArgs(r.Scan)
	}
	if e != nil {
		return a.sendRejection(task, p.SessionId, "Invalid scan or review options: "+e.Error())
	}
	root, e := workspace.ResultRoot(task, s.cwd, args)
	if e != nil {
		if task.Err() != nil {
			return a.finishSend(task, p.SessionId, task.Err(), acp.StopReasonEndTurn)
		}
		return a.sendRejection(task, p.SessionId, "Cannot determine the OCR target directory. Review requires a Git repository; check the session directory or use /scan for a non-Git directory.")
	}
	// Output failures stop OCR without marking the whole turn as user-cancelled.
	runTask, stopRunner := context.WithCancel(task)
	defer stopRunner()
	presenter := presentation.Progress{Binary: a.binary, Runner: a.runner, Notify: a.notify}
	o, progressErr := presenter.Collect(runTask, stopRunner, p.SessionId, orchestrator.Request{CWD: s.cwd, Args: args})
	if o.Kind == orchestrator.OutcomeTimedOut || errors.Is(task.Err(), context.DeadlineExceeded) {
		return a.reportTimeout(ctx, p.SessionId)
	}
	if progressErr != nil {
		return a.finishSend(task, p.SessionId, progressErr, acp.StopReasonEndTurn)
	}
	if o.Kind == orchestrator.OutcomeCancelled || task.Err() != nil {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	if o.Result != nil {
		s.state.SetLastRun(lastRunFrom(r, o.Result, root, s.cwd))
		text := presentation.FormatResult(o.Result, root)
		if o.Err != nil {
			text += "\nOCR failed: " + o.Err.Error()
		}
		resp, sendErr := a.sendTerminal(task, p.SessionId, text, acp.StopReasonEndTurn)
		if sendErr != nil {
			return resp, sendErr
		}
		if o.Err != nil {
			return acp.PromptResponse{}, o.Err
		}
		return resp, nil
	}
	if o.Err != nil {
		return acp.PromptResponse{}, o.Err
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

// Application-level rejections are completed guidance, not model refusals.
// Clients such as Zed discard the turn's messages on the refusal stop reason.
func (a *Agent) sendRejection(ctx context.Context, id acp.SessionId, text string) (acp.PromptResponse, error) {
	response, err := a.sendTerminal(ctx, id, text, acp.StopReasonEndTurn)
	if err == nil && response.StopReason == acp.StopReasonEndTurn && response.Meta == nil && ctx.Err() == nil {
		response.Meta = map[string]any{"ocr": map[string]any{"kind": "rejected"}}
	}
	return response, err
}

// lastRunFrom condenses a completed run into the follow-up context the intent
// parser keeps for the next prompt: operation and target from the parsed
// intent, covered files from the scan target, result comments, and review
// coverage. root is the run's result root (see workspace.ResultRoot) and cwd
// is the session directory the next scan will run in. A nil result means
// nothing ran and nothing is recorded.
func lastRunFrom(r intent.Result, o *orchestrator.Result, root, cwd string) *intent.LastRun {
	run := &intent.LastRun{}
	switch {
	case r.Review != nil:
		run.Operation = "review"
		run.Target = reviewRunTarget(r.Review)
	case r.Scan != nil:
		run.Operation = "scan"
		run.Target = scanRunTarget(r.Scan)
	default:
		return nil
	}
	run.Paths = runCoveredPaths(r, o, root, cwd)
	return run
}

func reviewRunTarget(rv *contract.ReviewIntent) string {
	switch rv.Type {
	case contract.ReviewTypeCommit:
		return "commit " + rv.Commit
	case contract.ReviewTypeRange:
		return rv.From + ".." + rv.To
	default:
		return "workspace changes"
	}
}

func scanRunTarget(sc *contract.ScanIntent) string {
	if len(sc.Paths) == 0 {
		return "the whole scan root"
	}
	return strings.Join(sc.Paths, ", ")
}

// runCoveredPaths collects the files a completed run touched so the next
// prompt can map "that file" back to a scan target. The parsed scan target
// seeds the list: a clean scan has no comments but still covered its paths.
// Result comments and review coverage name what the user saw and come next.
//
// Result paths are relative to the run's result root — the Git root for a
// review, the session cwd for a scan — while the follow-up scan runs in the
// session cwd. Every path is therefore resolved against the result root and
// re-expressed relative to the session cwd; entries outside the session cwd
// are dropped because a scan started from the session cannot reach them.
// Deduplication and the cap run after normalization so a workspace-wide
// review cannot flood the next parsing prompt.
func runCoveredPaths(r intent.Result, o *orchestrator.Result, root, cwd string) []string {
	base := sessionBase(cwd)
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		rel, ok := relativeToSession(p, root, base)
		if !ok || seen[rel] {
			return
		}
		seen[rel] = true
		paths = append(paths, rel)
	}
	if sc := r.Scan; sc != nil {
		for _, p := range sc.Paths {
			add(p)
		}
	}
	if o.Review != nil {
		for _, c := range o.Review.Comments {
			add(c.Path)
		}
		if m := o.Review.Manifest; m != nil && m.Coverage != nil {
			for _, item := range m.Coverage.Selected {
				add(item.Path)
			}
		}
	}
	if o.Scan != nil {
		for _, c := range o.Scan.Comments {
			add(c.Path)
		}
	}
	const maxRunPaths = 20
	if len(paths) > maxRunPaths {
		paths = paths[:maxRunPaths]
	}
	return paths
}

// sessionBase canonicalizes the session cwd so containment checks work even
// when the client handed us a path through a symlink; result roots are
// already canonical (workspace.ResultRoot evals symlinks).
func sessionBase(cwd string) string {
	base := filepath.Clean(cwd)
	if canonical, err := filepath.EvalSymlinks(base); err == nil {
		return canonical
	}
	return base
}

// relativeToSession resolves p against the run's result root and re-expresses
// it relative to the session cwd. It reports false for empty paths and for
// paths the session cwd cannot address, because a /scan hint or scan path for
// those would not execute from the session.
func relativeToSession(p, root, base string) (string, bool) {
	if p == "" {
		return "", false
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, p)
	}
	rel, err := filepath.Rel(base, filepath.Clean(abs))
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func (a *Agent) sendTerminal(ctx context.Context, id acp.SessionId, text string, reason acp.StopReason) (acp.PromptResponse, error) {
	err := a.update(ctx, id, text)
	return a.finishSend(ctx, id, err, reason)
}

func (a *Agent) finishSend(ctx context.Context, id acp.SessionId, err error, reason acp.StopReason) (acp.PromptResponse, error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return a.reportTimeout(ctx, id)
	}
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
	}
	if err != nil {
		return acp.PromptResponse{}, err
	}
	return acp.PromptResponse{StopReason: reason}, nil
}

// ACP v1 has no timeout stop reason. Preserve the machine-readable cause in
// metadata instead of using max_turn_requests, which means a different limit.
func timeoutResponse() acp.PromptResponse {
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn, Meta: map[string]any{"ocr": map[string]any{"kind": "timed_out", "retryable": true}}}
}

func (a *Agent) reportTimeout(ctx context.Context, id acp.SessionId) (acp.PromptResponse, error) {
	// The task deadline has expired, but its connection may still be usable.
	notice, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	// A best-effort notice must not replace the machine-readable turn outcome.
	// A broken transport still closes normally and may prevent response delivery.
	_ = a.update(notice, id, "OCR timed out before this turn completed. Retry or increase --turn-timeout.")
	return timeoutResponse(), nil
}

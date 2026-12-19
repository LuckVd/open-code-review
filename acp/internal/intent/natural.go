// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

var errParserTimeout = errors.New("parser timeout")

// parseNatural turns free text into an intent through one LLM tool call. There
// is no deterministic fallback: a failed call becomes a clarification or a
// rejection, never a keyword match.
func (p *Parser) parseNatural(ctx context.Context, text string, st *State) (Result, error) {
	if p.llm == nil {
		return RejectResult("natural-language parsing is unavailable because no parsing LLM is configured",
			"Use /review or /scan."), nil
	}

	req := LLMRequest{
		System: systemPrompt,
		User:   buildUserPrompt(text, st),
		Tool:   SubmitIntentTool(),
	}

	callCtx := ctx
	if p.timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeoutCause(ctx, p.timeout, errParserTimeout)
		defer cancel()
	}

	raw, reject, ok := p.callIntent(callCtx, req)
	if !ok {
		return reject, nil
	}

	// Some parsing models ignore the response-language instruction and answer,
	// for example, in Chinese for an English request. One corrective retry,
	// inside the same timeout budget, hands the model the script fact it
	// missed. The retry replaces the first response only when applyRaw would
	// act on it and its user-facing text no longer mismatches: a retry that
	// fails, decodes into a payload applyRaw would reject, or still mismatches
	// keeps the first response, because a wrong-language answer beats no answer.
	if wrong := scriptMismatch(text, userFacingText(raw)); wrong != "" {
		retry := LLMRequest{
			System: systemPrompt,
			User:   buildUserPrompt(text, st) + "\n\n" + scriptCorrection(wrong, proseScript(text)),
			Tool:   SubmitIntentTool(),
		}
		if fixed, _, ok := p.callIntent(callCtx, retry); ok {
			if msg, _ := unusableIntent(fixed); msg == "" && scriptMismatch(text, userFacingText(fixed)) == "" {
				raw = fixed
			}
		}
	}

	return p.applyRaw(ctx, st, raw)
}

// callIntent performs one constrained submit_intent call and decodes its
// payload. ok is false when the exchange failed at the protocol level and
// reject already holds the outcome for the user.
func (p *Parser) callIntent(callCtx context.Context, req LLMRequest) (raw *rawIntent, reject Result, ok bool) {
	call, err := p.llm.CallTool(callCtx, req)
	if err != nil {
		if errors.Is(context.Cause(callCtx), errParserTimeout) {
			return nil, RejectResult(fmt.Sprintf("natural-language parsing exceeded the configured parser timeout of %s; OCR has not started: %s", p.timeout, err),
				"Use /review or /scan to bypass the parsing model, or try again."), false
		}
		return nil, RejectResult("could not parse the request with the LLM: "+err.Error(),
			"Use /review or /scan, or try again."), false
	}
	if call.Name != submitIntentToolName {
		return nil, RejectResult("the LLM returned an unexpected tool: "+call.Name,
			"Try again, or use /review or /scan."), false
	}

	var parsed rawIntent
	dec := json.NewDecoder(bytes.NewReader(call.Arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return nil, RejectResult("the LLM returned a malformed intent: "+err.Error(),
			"Try again, or use /review or /scan."), false
	}
	if err := ensureEOF(dec); err != nil {
		return nil, RejectResult("the LLM returned trailing data after the intent: "+err.Error(),
			"Try again, or use /review or /scan."), false
	}
	return &parsed, Result{}, true
}

func ensureEOF(dec *json.Decoder) error {
	var extra json.RawMessage
	err := dec.Decode(&extra)
	if err == nil {
		return errors.New("extra JSON value")
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// unusableIntent returns the rejection applyRaw would produce for an intent
// it cannot act on, together with its hint; both are empty for a usable
// intent. parseNatural holds corrective retries to the same bar before one
// may replace the first response.
func unusableIntent(raw *rawIntent) (msg, hint string) {
	switch raw.Action {
	case actionReview:
		hint = "Try again, or use /review."
		if raw.Review == nil {
			return "the LLM returned action review without a review object", hint
		}
		switch raw.Review.Type {
		case reviewWorkspace, reviewRange, reviewCommit:
		default:
			return "the LLM returned an unknown review type: " + raw.Review.Type, hint
		}
	case actionScan:
		hint = "Try again, or use /scan."
		if raw.Scan == nil {
			return "the LLM returned action scan without a scan object", hint
		}
	case actionClarify:
		hint = "Try again, or use /review or /scan."
		if strings.TrimSpace(raw.Question) == "" {
			return "the LLM returned clarify without a question", hint
		}
	case actionReject:
		hint = "Try again, or use /review or /scan."
		if strings.TrimSpace(raw.Reason) == "" {
			return "the LLM returned reject without a reason", hint
		}
	default:
		return "the LLM returned an unknown action: " + raw.Action, "Try again, or use /review or /scan."
	}
	return "", ""
}

func (p *Parser) applyRaw(ctx context.Context, st *State, raw *rawIntent) (Result, error) {
	if msg, hint := unusableIntent(raw); msg != "" {
		p.clearPending(st)
		return RejectResult(msg, hint), nil
	}
	switch raw.Action {
	case actionReview:
		s := mergeReviewSlots(slotsFromState(st), raw)
		return p.finalizeReview(ctx, st, s)

	case actionScan:
		s := mergeScanSlots(slotsFromState(st), raw)
		return p.finalizeScan(ctx, st, s)

	case actionClarify:
		if raw.Review != nil || raw.Scan != nil {
			var partial *pendingSlots
			if raw.Review != nil {
				partial = mergeReviewSlots(slotsFromState(st), raw)
			} else {
				partial = mergeScanSlots(slotsFromState(st), raw)
			}
			p.storePending(st, partial, raw.Missing)
		} else {
			p.clearPending(st)
		}
		return ClarifyResult(raw.Question, raw.Missing...), nil
	}
	// unusableIntent admitted only actionReject here: the reason is non-empty.
	p.clearPending(st)
	return RejectResult(raw.Reason, raw.Hint), nil
}

// Omitted lists inherit compatible pending state; explicit lists (including
// empty arrays) replace it. Never concatenate targets or command options.
func mergeScanSlots(prev *pendingSlots, raw *rawIntent) *pendingSlots {
	s := &pendingSlots{action: actionScan, paths: append([]string(nil), raw.Scan.Paths...), extra: append([]string(nil), raw.Extra...)}
	if prev != nil && prev.action == actionScan {
		if raw.Scan.Paths == nil {
			s.paths = append([]string(nil), prev.paths...)
		}
		if raw.Extra == nil {
			s.extra = append([]string(nil), prev.extra...)
		}
	}
	return s
}

func mergeReviewSlots(prev *pendingSlots, raw *rawIntent) *pendingSlots {
	s := &pendingSlots{action: actionReview, extra: append([]string(nil), raw.Extra...)}
	if raw.Review.Type == reviewRange {
		s.reviewType = reviewRange
		s.from, s.to = raw.Review.From, raw.Review.To
	} else if raw.Review.Type == reviewCommit {
		s.reviewType = raw.Review.Type
		s.commit = raw.Review.Commit
	} else {
		s.reviewType = raw.Review.Type
	}
	if prev == nil || prev.action != actionReview || prev.reviewType != s.reviewType {
		return s
	}
	if raw.Extra == nil {
		s.extra = append([]string(nil), prev.extra...)
	}
	if s.reviewType == reviewWorkspace {
		return s
	}
	if s.from == "" {
		s.from = prev.from
	}
	if s.to == "" {
		s.to = prev.to
	}
	if s.commit == "" {
		s.commit = prev.commit
	}
	return s
}

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import (
	"context"
	"testing"
)

func TestStateLifecycle(t *testing.T) {
	st := NewState()
	if st.Pending() != nil {
		t.Fatal("new state should have no pending clarification")
	}

	st.setPending(&Pending{Action: "review", From: "main", Paths: []string{"a"}, Extra: []string{"--effort"}, Missing: []string{"to"}})
	got := st.Pending()
	if got.Action != "review" || got.From != "main" || len(got.Paths) != 1 || len(got.Missing) != 1 {
		t.Fatalf("pending = %+v", got)
	}

	// Pending must be a copy: mutating it cannot change stored state.
	got.From = "other"
	got.Paths[0] = "b"
	if again := st.Pending(); again.From != "main" || again.Paths[0] != "a" {
		t.Fatalf("stored pending was mutated through its copy: %+v", again)
	}

	st.Clear()
	if st.Pending() != nil {
		t.Fatal("Clear did not drop the pending clarification")
	}
}

func TestStateReplacesOnNewCommand(t *testing.T) {
	st := NewState()
	st.setPending(&Pending{Action: "review", From: "main", Missing: []string{"to"}})
	st.setPending(&Pending{Action: "scan", Missing: nil})
	if got := st.Pending(); got == nil || got.Action != "scan" {
		t.Fatalf("new command did not replace pending: %+v", got)
	}
}

func TestStateNilReceiver(t *testing.T) {
	var st *State
	if st.Pending() != nil {
		t.Fatal("nil state Pending should be nil")
	}
	st.Clear()
	st.setPending(&Pending{Action: "review"})
	st.setPending(nil)
}

func TestNewCommandReplacesPending(t *testing.T) {
	p := newTestParser(&fakeLLM{}, nil)
	st := NewState()
	if _, err := p.Parse(context.Background(), "/review --from main", st); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if st.Pending() == nil {
		t.Fatal("expected pending after incomplete range")
	}
	// A completed new command replaces and clears the pending clarification.
	r, err := p.Parse(context.Background(), "/scan", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireIntent(t, r)
	if st.Pending() != nil {
		t.Fatalf("pending not cleared by a new command: %+v", st.Pending())
	}
}

func TestRejectClearsPending(t *testing.T) {
	p := newTestParser(&fakeLLM{}, nil)
	st := NewState()
	if _, err := p.Parse(context.Background(), "/review --from main", st); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	r, err := p.Parse(context.Background(), "/foo", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireReject(t, r)
	if st.Pending() != nil {
		t.Fatalf("reject did not clear pending: %+v", st.Pending())
	}
}

func TestStateRecentLifecycle(t *testing.T) {
	st := NewState()
	if st.Recent() != nil {
		t.Fatal("new state should have no recent context")
	}

	st.setRecent(&Recent{Action: "review", ReviewType: "commit", Commit: "HEAD"})
	got := st.Recent()
	if got.Action != "review" || got.ReviewType != "commit" || got.Commit != "HEAD" {
		t.Fatalf("recent = %+v", got)
	}

	// Recent must be a copy: mutating it cannot change stored state.
	got.Commit = "other"
	if again := st.Recent(); again.Commit != "HEAD" {
		t.Fatalf("stored recent was mutated through its copy: %+v", again)
	}

	// Clear drops only the pending clarification; recent stays as context.
	st.setPending(&Pending{Action: "review", Missing: []string{"commit"}})
	st.Clear()
	if st.Pending() != nil {
		t.Fatal("Clear did not drop the pending clarification")
	}
	if st.Recent() == nil {
		t.Fatal("Clear dropped the recent context")
	}

	st.setRecent(&Recent{Action: "scan", Paths: []string{"a", "b"}})
	if got := st.Recent(); got.Action != "scan" || len(got.Paths) != 2 || got.Paths[0] != "a" || got.Paths[1] != "b" {
		t.Fatalf("recent not replaced: %+v", got)
	}
	st.Recent().Paths[0] = "c"
	if again := st.Recent(); again.Paths[0] != "a" {
		t.Fatalf("stored recent paths were mutated through a copy: %+v", again)
	}
}

func TestStateRecentNilReceiver(t *testing.T) {
	var st *State
	if st.Recent() != nil {
		t.Fatal("nil state Recent should be nil")
	}
	st.setRecent(&Recent{Action: "scan"})
	st.setRecent(nil)
}

func TestRecentRecordsCompletedCommands(t *testing.T) {
	p := newTestParser(&fakeLLM{}, nil)
	st := NewState()

	r, err := p.Parse(context.Background(), "/review --commit HEAD", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireIntent(t, r)
	rec := st.Recent()
	if rec == nil || rec.Action != "review" || rec.ReviewType != "commit" || rec.Commit != "HEAD" {
		t.Fatalf("commit review not recorded as recent: %+v", rec)
	}

	r, err = p.Parse(context.Background(), "/scan --path internal --path acp", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireIntent(t, r)
	rec = st.Recent()
	if rec == nil || rec.Action != "scan" || !equalArgs(rec.Paths, []string{"internal", "acp"}) {
		t.Fatalf("scan not recorded as recent: %+v", rec)
	}

	// An incomplete request must not overwrite the last completed command.
	r, err = p.Parse(context.Background(), "/review --from main", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireClarify(t, r, "to")
	if rec := st.Recent(); rec == nil || rec.Action != "scan" {
		t.Fatalf("clarify overwrote recent: %+v", rec)
	}

	// A rejected request must not overwrite the last completed command either.
	r, err = p.Parse(context.Background(), "/foo", st)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	requireReject(t, r)
	if rec := st.Recent(); rec == nil || rec.Action != "scan" {
		t.Fatalf("reject overwrote recent: %+v", rec)
	}
}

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
	if st.Delivered() != nil {
		t.Fatal("nil state Delivered should be nil")
	}
	st.Clear()
	st.setPending(&Pending{Action: "review"})
	st.setPending(nil)
	st.SetDelivered(&Delivered{Action: "scan"})
	st.SetDelivered(nil)
}

func TestDeliveredSurvivesClear(t *testing.T) {
	st := NewState()
	st.SetDelivered(&Delivered{Action: "scan", Targets: []string{"points.py"}, Status: "complete", Findings: 3})
	got := st.Delivered()
	if got == nil || got.Action != "scan" || got.Status != "complete" || got.Findings != 3 || len(got.Targets) != 1 {
		t.Fatalf("delivered = %+v", got)
	}
	// Delivered must be a copy: mutating it cannot change stored state.
	got.Targets[0] = "other.py"
	if again := st.Delivered(); again.Targets[0] != "points.py" {
		t.Fatalf("stored delivered was mutated through its copy: %+v", again)
	}

	// Clear drops only the pending clarification; the delivered summary stays
	// so the next turn can still resolve references to it.
	st.setPending(&Pending{Action: "review", Missing: []string{"to"}})
	st.Clear()
	if st.Pending() != nil {
		t.Fatal("Clear did not drop the pending clarification")
	}
	if st.Delivered() == nil {
		t.Fatal("Clear dropped the delivered summary")
	}

	// A new delivery replaces the old one.
	st.SetDelivered(&Delivered{Action: "review", Targets: []string{"workspace changes"}})
	if got := st.Delivered(); got.Action != "review" || len(got.Targets) != 1 {
		t.Fatalf("replacement delivered = %+v", got)
	}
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

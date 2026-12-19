// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package intent

import "sync"

// Pending holds one clarification per session, not a conversation history.
type Pending struct {
	Action     string // "review" or "scan"
	ReviewType string // workspace | range | commit, when Action is review
	From       string
	To         string
	Commit     string
	Paths      []string
	Extra      []string
	Missing    []string
}

// LastRun summarizes the most recent completed review or scan of a session.
// It is history, not a clarification: a follow-up prompt may reference its
// files ("that file", "the same one"), and it survives until the next
// completed run replaces it. Cancels and pending-clarification drops keep it.
type LastRun struct {
	Operation string   // "review" or "scan"
	Target    string   // what ran: "workspace", a ref range or commit, or the scanned paths
	Paths     []string // files the run covered or commented on
}

// State holds at most one pending clarification plus the last completed run.
type State struct {
	mu      sync.Mutex
	pending *Pending
	last    *LastRun
}

// NewState returns an empty clarification state.
func NewState() *State { return &State{} }

// Pending returns a deep copy of the pending clarification, or nil.
func (s *State) Pending() *Pending {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return clonePending(s.pending)
}

func (s *State) setPending(p *Pending) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = clonePending(p)
}

// SetLastRun records the summary of a completed run, replacing any previous one.
func (s *State) SetLastRun(run *LastRun) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = cloneLastRun(run)
}

// LastRun returns a deep copy of the recorded run, or nil.
func (s *State) LastRun() *LastRun {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneLastRun(s.last)
}

func cloneLastRun(r *LastRun) *LastRun {
	if r == nil {
		return nil
	}
	c := *r
	c.Paths = append([]string(nil), r.Paths...)
	return &c
}

// Clear drops the clarification when a command ends or is replaced. The last
// completed run is session history and stays recorded.
func (s *State) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
}

func clonePending(p *Pending) *Pending {
	if p == nil {
		return nil
	}
	c := *p
	c.Paths = append([]string(nil), p.Paths...)
	c.Extra = append([]string(nil), p.Extra...)
	c.Missing = append([]string(nil), p.Missing...)
	return &c
}

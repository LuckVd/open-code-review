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

// Delivered summarizes the report the previous turn produced, so a follow-up
// that refers to "that" or "it" can be resolved against what was actually run.
// It carries no report text and no conversation history.
type Delivered struct {
	Action   string   `json:"action"`           // "review" or "scan"
	Targets  []string `json:"targets"`          // scanned paths, or review refs
	Status   string   `json:"status,omitempty"` // CLI report status
	Findings int      `json:"findings"`
}

// State holds at most one pending clarification plus the previous turn's
// delivered outcome.
type State struct {
	mu        sync.Mutex
	pending   *Pending
	delivered *Delivered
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

// Delivered returns a deep copy of the previous turn's delivered summary, or nil.
func (s *State) Delivered() *Delivered {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneDelivered(s.delivered)
}

// SetDelivered records what the previous turn reported. It replaces any older
// summary; pass nil to drop it.
func (s *State) SetDelivered(d *Delivered) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delivered = cloneDelivered(d)
}

func (s *State) setPending(p *Pending) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = clonePending(p)
}

// Clear drops the pending clarification when a command ends or is replaced.
// The delivered summary stays until the next turn reports a new outcome.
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

func cloneDelivered(d *Delivered) *Delivered {
	if d == nil {
		return nil
	}
	c := *d
	c.Targets = append([]string(nil), d.Targets...)
	return &c
}

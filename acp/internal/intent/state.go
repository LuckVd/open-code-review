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

// Last records the most recently completed run of a session: the operation it
// ran and the files it reported findings on. A follow-up prompt needs this
// context to stay on the files the previous run already covered; it is a
// single record, not a conversation history.
type Last struct {
	Action     string   `json:"action"`                // "scan" or "review"
	ReviewType string   `json:"review_type,omitempty"` // workspace | range | commit, when Action is review
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Commit     string   `json:"commit,omitempty"`
	Paths      []string `json:"paths,omitempty"`    // scan scope; empty means the whole scan root
	Findings   []string `json:"findings,omitempty"` // files with findings, deduplicated and capped
}

// State holds at most one pending clarification and the last completed run.
type State struct {
	mu      sync.Mutex
	pending *Pending
	last    *Last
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

// Last returns a deep copy of the last completed run, or nil.
func (s *State) Last() *Last {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneLast(s.last)
}

// SetLast records the completed run of the current turn. A nil argument drops
// the record.
func (s *State) SetLast(l *Last) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = cloneLast(l)
}

// ClearPending drops the clarification when a command ends or is replaced.
// The last completed run is session history and survives.
func (s *State) ClearPending() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
}

// Clear drops all session state: the clarification and the last completed
// run. Only session teardown uses this.
func (s *State) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	s.last = nil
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

func cloneLast(l *Last) *Last {
	if l == nil {
		return nil
	}
	c := *l
	c.Paths = append([]string(nil), l.Paths...)
	c.Findings = append([]string(nil), l.Findings...)
	return &c
}

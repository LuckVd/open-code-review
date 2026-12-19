// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alibaba/open-code-review/internal/llm"
	anthropic "github.com/anthropics/anthropic-sdk-go"
)

// blobRecords returns the message_blob records of a session file keyed by id.
func blobRecords(t *testing.T, records []map[string]any) map[int64]map[string]any {
	t.Helper()
	blobs := make(map[int64]map[string]any)
	for _, r := range records {
		if r["type"] != "message_blob" {
			continue
		}
		id, ok := r["id"].(float64)
		if !ok {
			t.Fatalf("message_blob without numeric id: %v", r)
		}
		msg, ok := r["message"].(map[string]any)
		if !ok {
			t.Fatalf("message_blob %v without message object: %v", id, r["message"])
		}
		blobs[int64(id)] = msg
	}
	return blobs
}

// llmRequestRecords returns the llm_request records of a session file.
func llmRequestRecords(records []map[string]any) []map[string]any {
	var out []map[string]any
	for _, r := range records {
		if r["type"] == "llm_request" {
			out = append(out, r)
		}
	}
	return out
}

// reconstructCompactMessages resolves an llm_request record's message_refs
// against the message_blob records of the same file, in message order. This is
// the documented reconstruction rule for compact requests.
func reconstructCompactMessages(t *testing.T, records []map[string]any, req map[string]any) []map[string]any {
	t.Helper()
	if _, hasFull := req["messages"]; hasFull {
		t.Fatalf("compact llm_request must not carry a full messages array: %v", req)
	}
	refs, ok := req["message_refs"].([]any)
	if !ok {
		t.Fatalf("compact llm_request without message_refs: %v", req)
	}
	blobs := blobRecords(t, records)
	out := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		id, ok := ref.(float64)
		if !ok {
			t.Fatalf("non-numeric message_ref %v", ref)
		}
		msg, ok := blobs[int64(id)]
		if !ok {
			t.Fatalf("llm_request references blob %d which the file never defines", int64(id))
		}
		out = append(out, msg)
	}
	return out
}

// marshalMessages renders reconstructed messages for byte-level comparison
// against the expected projection.
func marshalMessages(t *testing.T, msgs []map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(msgs)
	if err != nil {
		t.Fatalf("marshal reconstructed messages: %v", err)
	}
	return data
}

// canonicalJSON renders v through a map round-trip so both sides of a
// comparison share Go's map-key JSON ordering (blob messages come back from
// readJSONLRecords as maps).
func canonicalJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var generic any
	if err := json.Unmarshal(data, &generic); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	return out
}

// expectMessages builds the canonical byte image of a projected message slice
// for comparison with reconstructed ones.
func expectMessages(t *testing.T, msgs []llm.Message) []byte {
	t.Helper()
	return canonicalJSON(t, copyMessagesForJSON(msgs))
}

// TestAppendTaskRecord_PersistsToolCallsAndNativePayload guards
// copyMessagesForJSON through the compact pool path: the messages a compact
// llm_request reconstructs to must be a self-contained, replayable projection
// of what was actually sent — including tool_calls (previously dropped) and,
// for an assistant history turn carrying replay state, its native_payload with
// fields like a thinking signature intact.
func TestAppendTaskRecord_PersistsToolCallsAndNativePayload(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()
	sh := New(repoDir, "main", "test-model", SessionOptions{ReviewMode: ReviewModeWorkspace})
	fs := sh.GetOrCreateFileSession("file.go")

	native := llm.NativeTurn{
		Family: "anthropic-messages",
		Payload: anthropic.MessageParam{
			Role: anthropic.MessageParamRoleAssistant,
			Content: []anthropic.ContentBlockParamUnion{
				anthropic.NewThinkingBlock("sig-xyz", "thinking"),
			},
		},
	}
	toolCalls := []llm.ToolCall{{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "code_comment", Arguments: "{}"}}}
	msgs := []llm.Message{
		llm.NewTextMessage("user", "hi"),
		llm.NewToolCallMessage("", toolCalls, native, "thinking text"),
	}
	fs.AppendTaskRecord(MainTask, msgs)
	sh.Finalize()

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, sh.SessionID))
	reqs := llmRequestRecords(records)
	if len(reqs) != 1 {
		t.Fatalf("llm_request records = %d, want 1", len(reqs))
	}
	if blobs := blobRecords(t, records); len(blobs) != 2 {
		t.Fatalf("message_blob records = %d, want 2 (one per unique message)", len(blobs))
	}
	reconstructed := reconstructCompactMessages(t, records, reqs[0])
	if got, want := marshalMessages(t, reconstructed), expectMessages(t, msgs); !bytes.Equal(got, want) {
		t.Fatalf("reconstructed messages mismatch:\n got: %s\nwant: %s", got, want)
	}
	assistantMsg := reconstructed[1]
	if _, ok := assistantMsg["tool_calls"]; !ok {
		t.Errorf("tool_calls missing from persisted request message: %v", assistantMsg)
	}
	np, ok := assistantMsg["native_payload"].(map[string]any)
	if !ok {
		t.Fatalf("native_payload missing from persisted request message: %v", assistantMsg)
	}
	payload, err := json.Marshal(np["payload"])
	if err != nil {
		t.Fatalf("marshal native_payload.payload: %v", err)
	}
	if !bytes.Contains(payload, []byte(`"signature":"sig-xyz"`)) {
		t.Errorf("thinking signature not preserved in request message: %s", payload)
	}
}

// Exported sessions need the same opaque replay metadata as native requests;
// the compact pool stores it on the message blobs it deduplicates to.
func TestAppendTaskRecord_PersistsToolCallExtraContent(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()
	sh := New(repoDir, "main", "test-model", SessionOptions{ReviewMode: ReviewModeWorkspace})
	fs := sh.GetOrCreateFileSession("file.go")

	toolCalls := []llm.ToolCall{{
		ID:           "call_1",
		Type:         "function",
		Function:     llm.FunctionCall{Name: "file_read", Arguments: "{}"},
		ExtraContent: json.RawMessage(`{"google":{"thought_signature":"sig-abc-123"}}`),
	}}
	msgs := []llm.Message{
		llm.NewTextMessage("user", "hi"),
		llm.NewToolCallMessage("", toolCalls, llm.NativeTurn{}, ""),
	}
	fs.AppendTaskRecord(MainTask, msgs)
	sh.Finalize()

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, sh.SessionID))
	reqs := llmRequestRecords(records)
	if len(reqs) != 1 {
		t.Fatalf("llm_request records = %d, want 1", len(reqs))
	}
	reconstructed := reconstructCompactMessages(t, records, reqs[0])
	payload, err := json.Marshal(reconstructed)
	if err != nil {
		t.Fatalf("marshal reconstructed messages: %v", err)
	}
	if !bytes.Contains(payload, []byte(`"thought_signature":"sig-abc-123"`)) {
		t.Errorf("extra_content not preserved in reconstructed llm_request messages: %s", payload)
	}
}

// TestMessagePoolDedupAndReconstruction drives the core storage contract: a
// growing conversation stores each unique message once, references blobs in
// message order, and every request reconstructs byte-identically.
func TestMessagePoolDedupAndReconstruction(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()
	sh := New(repoDir, "main", "test-model", SessionOptions{})
	fs := sh.GetOrCreateFileSession("file.go")

	turn1 := []llm.Message{
		llm.NewTextMessage("system", "system prompt"),
		llm.NewTextMessage("user", "review file.go"),
	}
	rec1 := fs.AppendTaskRecord(MainTask, turn1)
	rec1.SetResponse(nil, 0) // exercise the failure path alongside requests

	turn2 := append(append([]llm.Message{}, turn1...),
		llm.NewTextMessage("assistant", "finding 1"),
		llm.NewTextMessage("user", "tool result goes here"),
	)
	fs.AppendTaskRecord(MainTask, turn2)
	sh.Finalize()

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, sh.SessionID))
	reqs := llmRequestRecords(records)
	if len(reqs) != 2 {
		t.Fatalf("llm_request records = %d, want 2", len(reqs))
	}
	if blobs := blobRecords(t, records); len(blobs) != 4 {
		t.Fatalf("message_blob records = %d, want 4 (two unique messages per turn, first two shared)", len(blobs))
	}
	for i, req := range reqs {
		reconstructed := reconstructCompactMessages(t, records, req)
		want := turn1
		if i == 1 {
			want = turn2
		}
		if got, wantB := marshalMessages(t, reconstructed), expectMessages(t, want); !bytes.Equal(got, wantB) {
			t.Fatalf("request %d reconstructed messages mismatch:\n got: %s\nwant: %s", i+1, got, wantB)
		}
	}
}

// TestMessagePoolCompressionShift reproduces what memory compression does to
// the array: the summary replaces the second slot and unchanged trailing
// messages shift left. Deduplication is keyed on message content, not array
// position, so shifted messages must resolve to their existing blobs and only
// the updated summary plus new turns are written.
func TestMessagePoolCompressionShift(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()
	sh := New(repoDir, "main", "test-model", SessionOptions{})
	fs := sh.GetOrCreateFileSession("file.go")

	system := llm.NewTextMessage("system", "system prompt")
	turn1 := []llm.Message{
		system,
		llm.NewTextMessage("user", "old turn 1"),
		llm.NewTextMessage("assistant", "old answer 1"),
		llm.NewTextMessage("user", "old turn 2"),
		llm.NewTextMessage("assistant", "old answer 2"),
	}
	fs.AppendTaskRecord(MainTask, turn1)

	// messages[0] unchanged, messages[1] replaced by the compressed summary,
	// the surviving tail shifted left, one new user turn appended.
	turn2 := []llm.Message{
		system,
		llm.NewTextMessage("user", "compressed summary"),
		turn1[3],
		turn1[4],
		llm.NewTextMessage("user", "next turn"),
	}
	fs.AppendTaskRecord(MainTask, turn2)
	sh.Finalize()

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, sh.SessionID))
	reqs := llmRequestRecords(records)
	if len(reqs) != 2 {
		t.Fatalf("llm_request records = %d, want 2", len(reqs))
	}
	// 7 unique messages total; the shift must not duplicate turn1[3]/turn1[4].
	if blobs := blobRecords(t, records); len(blobs) != 7 {
		t.Fatalf("message_blob records = %d, want 7 (shifted messages must reuse existing blobs)", len(blobs))
	}
	reconstructed := reconstructCompactMessages(t, records, reqs[1])
	if got, want := marshalMessages(t, reconstructed), expectMessages(t, turn2); !bytes.Equal(got, want) {
		t.Fatalf("post-compression reconstruction mismatch:\n got: %s\nwant: %s", got, want)
	}
}

// Grouping requests keep the legacy full messages array: the viewer decodes
// llm_request.messages for GroupingTask only, and keeping that field there
// preserves viewer behavior with zero migration.
func TestGroupingTaskKeepsFullMessages(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()
	sh := New(repoDir, "main", "test-model", SessionOptions{})
	fs := sh.GetOrCreateFileSession("file.go")

	msgs := []llm.Message{llm.NewTextMessage("user", "group these files")}
	fs.AppendTaskRecord(GroupingTask, msgs)
	sh.Finalize()

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, sh.SessionID))
	reqs := llmRequestRecords(records)
	if len(reqs) != 1 {
		t.Fatalf("llm_request records = %d, want 1", len(reqs))
	}
	if _, ok := reqs[0]["messages"]; !ok {
		t.Fatal("grouping llm_request lost its full messages array")
	}
	if _, ok := reqs[0]["message_refs"]; ok {
		t.Error("grouping llm_request must not use message_refs")
	}
	if blobs := blobRecords(t, records); len(blobs) != 0 {
		t.Errorf("grouping-only session wrote %d message_blob records, want 0", len(blobs))
	}
}

// Analysis trace files keep the legacy full-messages form: behavior analysis
// consumes them differently and the initial fix stays scoped to regular
// session files.
func TestAnalysisTraceKeepsFullMessages(t *testing.T) {
	setTestHome(t, t.TempDir())
	artifactDir := t.TempDir()
	repoDir := t.TempDir()
	sh := NewAnalysisTrace("trace-report", artifactDir, repoDir, "test-model", SessionOptions{})
	fs := sh.GetOrCreateFileSession("file.go")

	msgs := []llm.Message{
		llm.NewTextMessage("system", "system prompt"),
		llm.NewTextMessage("user", "analyze this"),
	}
	fs.AppendTaskRecord(MainTask, msgs)
	sh.Finalize()

	records := readJSONLRecords(t, filepath.Join(artifactDir, "trace.jsonl"))
	reqs := llmRequestRecords(records)
	if len(reqs) != 1 {
		t.Fatalf("llm_request records = %d, want 1", len(reqs))
	}
	if _, ok := reqs[0]["messages"]; !ok {
		t.Fatal("analysis trace llm_request lost its full messages array")
	}
	if _, ok := reqs[0]["message_refs"]; ok {
		t.Error("analysis trace llm_request must not use message_refs")
	}
	if blobs := blobRecords(t, records); len(blobs) != 0 {
		t.Errorf("analysis trace wrote %d message_blob records, want 0", len(blobs))
	}
}

// TestCompactSessionGrowsSubQuadratically pins the storage curve: for a
// conversation that grows by appending, compact files must track the newly
// added content (linear in turns), not the re-serialized history (quadratic).
// The same conversation written in legacy form — an analysis trace — is the
// reference point.
func TestCompactSessionGrowsSubQuadratically(t *testing.T) {
	setTestHome(t, t.TempDir())
	repoDir := t.TempDir()

	legacyDir := t.TempDir()
	compact := New(repoDir, "main", "test-model", SessionOptions{})
	legacy := NewAnalysisTrace("legacy-report", legacyDir, repoDir, "test-model", SessionOptions{})

	const turns = 60
	msgSize := 2048
	compactFS := compact.GetOrCreateFileSession("file.go")
	legacyFS := legacy.GetOrCreateFileSession("file.go")
	var msgs []llm.Message
	msgs = append(msgs, llm.NewTextMessage("system", strings.Repeat("s", msgSize)))
	for i := 0; i < turns; i++ {
		// A unique prefix keeps every turn's message distinct so the blob
		// count is exactly one per message.
		msgs = append(msgs, llm.NewTextMessage("user", fmt.Sprintf("turn-%04d|", i)+strings.Repeat("x", msgSize)))
		compactFS.AppendTaskRecord(MainTask, msgs)
		legacyFS.AppendTaskRecord(MainTask, msgs)
	}
	compact.Finalize()
	legacy.Finalize()

	compactData, err := os.ReadFile(sessionJSONLPath(t, repoDir, compact.SessionID))
	if err != nil {
		t.Fatalf("read compact session: %v", err)
	}
	legacyData, err := os.ReadFile(filepath.Join(legacyDir, "trace.jsonl"))
	if err != nil {
		t.Fatalf("read legacy trace: %v", err)
	}

	records := readJSONLRecords(t, sessionJSONLPath(t, repoDir, compact.SessionID))
	if blobs := blobRecords(t, records); len(blobs) != turns+1 {
		t.Fatalf("message_blob records = %d, want %d (one per unique message)", len(blobs), turns+1)
	}
	// Linear: the compact file stays within a small constant factor of the
	// fresh content it stores. Quadratic legacy output is ~turns/2 times
	// larger here; assert a conservative 10x gap.
	if int64(len(compactData))*10 >= int64(len(legacyData)) {
		t.Fatalf("compact session %d bytes is not materially smaller than legacy %d bytes", len(compactData), len(legacyData))
	}
}

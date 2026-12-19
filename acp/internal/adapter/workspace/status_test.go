// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestHasPendingChanges(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if HasPendingChanges(context.Background(), root) {
		t.Fatal("fresh repository reported pending changes")
	}
	if err := os.WriteFile(filepath.Join(root, "pending.go"), []byte("package pending\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !HasPendingChanges(context.Background(), root) {
		t.Fatal("untracked file not reported as pending change")
	}
	if !HasPendingChanges(context.Background(), filepath.Join(root, "missing")) {
		t.Fatal("failed probe must fall back to pending")
	}
}

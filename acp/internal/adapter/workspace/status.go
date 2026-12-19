// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package workspace

import (
	"bytes"
	"context"
	"os/exec"
	"time"
)

// HasPendingChanges reports whether the Git repository at root holds any
// staged, unstaged, or untracked change, which is the change set a workspace
// review covers. A failed probe counts as pending so the caller keeps the
// normal run and the CLI reports its own skip reason.
func HasPendingChanges(ctx context.Context, root string) bool {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, "git", "-C", root, "status", "--porcelain")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return true
	}
	return len(bytes.TrimSpace(out)) > 0
}

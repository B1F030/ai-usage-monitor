// SPDX-License-Identifier: SUL-1.0

package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness/cursor"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func employeeReporting(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || (args[0] != "chatgpt" && args[0] != "claude" && args[0] != "antigravity" && args[0] != cursor.ID) {
		fmt.Fprintln(stderr, "use the reporting command from the portal where you signed in")
		return 2
	}
	dir, err := agent.DataDir()
	if err != nil {
		fmt.Fprintln(stderr, "locating local reporting data:", err)
		return 1
	}
	if args[0] == cursor.ID {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := cursor.PrepareCLI(ctx, dir, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if status := enroll(args[1:], stdout, stderr); status != 0 {
		return status
	}
	if err := sharing.Allow(dir, agentlink.AccountRef{ProviderID: args[0], ExternalID: sharing.AllLocalAccounts}, time.Now()); err != nil {
		fmt.Fprintln(stderr, "recording local reporting consent:", err)
		return 1
	}
	switch args[0] {
	case "claude":
		if status := statusline([]string{"install"}, stdout, stderr); status != 0 {
			return status
		}
	case "antigravity":
		if status := antigravityStatusline([]string{"install"}, stdout, stderr); status != 0 {
			return status
		}
	}
	if err := manageService("install"); err != nil {
		fmt.Fprintln(stderr, "Device paired, but background reporting could not start. Retry with the recovery command in the reporting portal:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Background reporting started. You can close this terminal.")
	return 0
}

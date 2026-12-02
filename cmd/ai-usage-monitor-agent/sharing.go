// SPDX-License-Identifier: SUL-1.0

package main

import (
	"context"
	"fmt"
	"io"
	"net/mail"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness/antigravity"
	"github.com/B1F030/ai-usage-monitor/internal/harness/cursor"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func sharingCommand(args []string, stdout, stderr io.Writer) int {
	dir, err := agent.DataDir()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if args[0] == "accounts" && len(args) == 1 {
		sources, err := harnesses(dir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		grants, err := sharing.Load(dir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var rows []string
		for _, s := range sources {
			accounts, err := s.Discover(context.Background())
			if err != nil {
				fmt.Fprintf(stderr, "%s: account discovery unavailable\n", s.ID())
				continue
			}
			for _, a := range accounts {
				rows = append(rows, fmt.Sprintf("%s\t%s\t%s\tshared=%t", a.Ref.ProviderID, a.Ref.ExternalID, a.Label, grants.Allows(a.Ref, time.Time{})))
			}
		}
		sort.Strings(rows)
		for _, row := range rows {
			fmt.Fprintln(stdout, row)
		}
		return 0
	}
	if len(args) != 3 || (args[0] != "share" && args[0] != "unshare") {
		fmt.Fprintln(stderr, "usage: accounts | (share|unshare) PROVIDER ACCOUNT_ID")
		return 2
	}
	ref := agentlink.AccountRef{ExternalID: strings.TrimSpace(args[2])}
	switch strings.ToLower(args[1]) {
	case "codex", "chatgpt":
		ref.ProviderID = "chatgpt"
	case "claudecode", "claude-code", "claude":
		ref.ProviderID = "claude"
	case "antigravity", cursor.ID:
		ref.ProviderID = strings.ToLower(args[1])
		ref.ExternalID = strings.ToLower(ref.ExternalID)
		address, err := mail.ParseAddress(ref.ExternalID)
		if err != nil || address.Address != ref.ExternalID {
			fmt.Fprintln(stderr, "the provider login email is required")
			return 2
		}
	default:
		fmt.Fprintln(stderr, "unknown subscription provider")
		return 2
	}
	if ref.ExternalID == "" || ref.ExternalID == sharing.AllLocalAccounts || len(ref.ExternalID) > 254 || strings.ContainsAny(ref.ExternalID, " \r\n\t") || strings.HasPrefix(ref.ExternalID, "sk-") {
		fmt.Fprintln(stderr, "use the account identifier shown by accounts")
		return 2
	}
	if args[0] == "share" {
		err = sharing.Allow(dir, ref, time.Now())
	} else {
		err = sharing.Revoke(dir, ref)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "local sharing settings saved")
	return 0
}

func captureAntigravity(stdout, stderr io.Writer) int {
	dir, err := agent.DataDir()
	if err == nil {
		var n int
		n, err = antigravity.New(dir).Capture(os.Stdin, time.Now())
		if err == nil && n > 0 {
			fmt.Fprintf(stdout, "Antigravity · %d quota buckets", n)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "Antigravity quota observation unavailable")
	}
	return 0
}

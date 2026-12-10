// SPDX-License-Identifier: SUL-1.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/harness/antigravity"
	"github.com/B1F030/ai-usage-monitor/internal/harness/claudecode"
	"github.com/B1F030/ai-usage-monitor/internal/harness/codex"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

// doctorCommand prints the local collection state an operator would otherwise
// gather by hand. It never prints a token.
func doctorCommand(args []string, stdout, stderr io.Writer) int {
	probe := false
	for _, arg := range args {
		switch arg {
		case "--probe":
			probe = true
		case "-h", "--help":
			fmt.Fprintln(stderr, "usage:", version.AgentBinary, "doctor [--probe]")
			return 0
		default:
			fmt.Fprintln(stderr, "usage:", version.AgentBinary, "doctor [--probe]")
			return 2
		}
	}

	dir, err := agent.DataDir()
	if err != nil {
		fmt.Fprintln(stderr, "doctor:", err)
		return 1
	}
	home, err := agent.HomeDir()
	if err != nil {
		fmt.Fprintln(stderr, "doctor:", err)
		return 1
	}
	fmt.Fprintln(stdout, "agent", version.Version)
	fmt.Fprintln(stdout, "data-dir", dir)
	fmt.Fprintln(stdout, "home", home)

	grants, err := sharing.Load(dir)
	if err != nil {
		fmt.Fprintln(stderr, "doctor: reading local sharing settings:", err)
		return 1
	}
	refs := make([]string, 0, len(grants))
	for ref, since := range grants {
		refs = append(refs, ref.ProviderID+"\t"+ref.ExternalID+"\tsince="+diagnoseTime(since))
	}
	sort.Strings(refs)
	for _, ref := range refs {
		fmt.Fprintln(stdout, "grant", ref)
	}
	if len(refs) == 0 {
		fmt.Fprintln(stdout, "grant -")
	}

	if path, err := codex.BinaryPath(); err == nil {
		fmt.Fprintln(stdout, "cli codex", path)
	} else {
		fmt.Fprintln(stdout, "cli codex -")
	}
	fmt.Fprintln(stdout, "cli antigravity", antigravityDiagnosis(home))
	ctx := context.Background()
	local := antigravity.DiagnoseLocal(ctx, probe)
	fmt.Fprintf(stdout, "antigravity local\trunning=%t\tpid=%d\tports=%d\ttoken=%t\taccount=%s\tplan=%s\twindows=%d\terror=%s\n",
		local.Running, local.PID, local.Ports, local.Token, diagnoseText(local.Email), diagnoseText(local.Plan),
		local.Windows, diagnoseText(local.Error))

	harness := claudecode.New(home, dir)
	for _, d := range harness.Diagnose(ctx, probe) {
		fmt.Fprintf(stdout, "account claude\t%s\t%s\tdir=%s\tdefault=%t\tcredentials=%s\texpires=%s\tstatusline=%s\tpoll-attempt=%s\tpoll-retry=%s\n",
			d.Ref.ExternalID, d.Label, d.ConfigDir, d.DefaultDir, diagnoseSource(d.Credential),
			diagnoseTime(d.TokenExpiresAt), diagnoseTime(d.CapturedAt), diagnoseTime(d.PollLastAttempt), diagnoseTime(d.PollRetryUntil))
		if probe {
			fmt.Fprintf(stdout, "probe claude\t%s\tstatus=%d\twindows=%d\terror=%s\n",
				d.Ref.ExternalID, d.ProbeStatus, d.ProbeWindows, diagnoseText(d.ProbeError))
		}
	}
	return 0
}

// antigravityDiagnosis reports whether the CLI is reachable and whether its
// status line is wired to the capture command.
func antigravityDiagnosis(home string) string {
	path, err := exec.LookPath("agy")
	if err != nil {
		path = "-"
	}
	statusline := "missing"
	data, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")) //nolint:gosec // user's own CLI settings
	if err == nil {
		var settings struct {
			StatusLine *struct {
				Command string `json:"command"`
			} `json:"statusLine"`
		}
		if json.Unmarshal(data, &settings) == nil && settings.StatusLine != nil {
			statusline = "custom"
			if strings.HasSuffix(strings.TrimSpace(settings.StatusLine.Command), " "+antigravityCommand) {
				statusline = "configured"
			}
		}
	}
	return "path=" + path + " statusline=" + statusline
}

func diagnoseTime(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return at.UTC().Format(time.RFC3339)
}

func diagnoseSource(source string) string {
	if source == "" {
		return "none"
	}
	return source
}

func diagnoseText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "-"
	}
	// A probe error is a status line, not a document; keep it one line.
	return strings.ReplaceAll(text, "\n", " ")
}

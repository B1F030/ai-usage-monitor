// SPDX-License-Identifier: SUL-1.0

package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

const (
	pollInterval   = agentlink.DefaultScanInterval
	pollTimeout    = 20 * time.Second
	appServerBin   = "codex"
	appServerBinID = "app-server"
)

var errCodexNotFound = errors.New("codex not found")

// PollInterval is the cadence for app-server reads.
func (h *Harness) PollInterval() time.Duration { return pollInterval }

// Poll reads fresh quota windows for an explicitly shared login. It never handles credentials itself: the
// official binary uses its own auth.
func (h *Harness) Poll(ctx context.Context, cfg agentlink.AgentConfig) ([]agentlink.MeterReport, error) {
	if _, err := appServerPath(); err != nil {
		return nil, nil
	}

	acct, err := h.accountForScan()
	if err != nil {
		return nil, err
	}
	if acct == nil {
		return nil, nil
	}
	allowed := false
	for _, a := range cfg.Accounts {
		if a.Ref == acct.Ref && a.Status != "dismissed" {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()

	reports, used, err := h.pollAppServer(ctx, acct)
	if err != nil {
		return nil, err
	}
	if used != nil {
		h.setAccount(used)
	}
	return reports, nil
}

func (h *Harness) pollAppServer(ctx context.Context, acct *agentlink.DiscoveredAccount) ([]agentlink.MeterReport, *agentlink.DiscoveredAccount, error) {
	client, err := startAppServer(ctx)
	if err != nil {
		if errors.Is(err, errCodexNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	defer client.close()

	if err := client.initialize(ctx); err != nil {
		return nil, nil, err
	}

	limits, err := client.readRateLimits(ctx)
	if err != nil {
		return nil, nil, err
	}
	// Older clients lack account/usage/read. A missing optional summary
	// never creates a zero observation or erases supported quota windows.
	var usage struct {
		Summary struct {
			LifetimeTokens *int64 `json:"lifetimeTokens"`
		} `json:"summary"`
	}
	usageErr := client.call(ctx, "account/usage/read", map[string]any{}, &usage)
	identity, err := client.readAccount(ctx)
	if err != nil {
		return nil, nil, err
	}
	if identity == nil || acct == nil {
		return nil, nil, errors.New("quota account identity unavailable")
	}
	if identity.Ref != acct.Ref && !(strings.HasPrefix(identity.Ref.ExternalID, "email:") && strings.EqualFold(identity.Label, acct.Label)) {
		return nil, nil, errors.New("quota account identity changed")
	}
	if limits.AccountID != "" && !strings.HasPrefix(acct.Ref.ExternalID, "email:") && limits.AccountID != acct.Ref.ExternalID {
		return nil, nil, errors.New("quota account identity changed")
	}
	if !strings.HasPrefix(acct.Ref.ExternalID, "email:") {
		after, present, err := h.accountFromAuth()
		if err != nil || (present && (after == nil || after.Ref != acct.Ref)) {
			return nil, nil, errors.New("quota account identity changed")
		}
	}
	now := h.nowTime().UTC()
	reports := appServerReports(acct.Ref, limits.RateLimits, now)
	keys := make([]string, 0, len(limits.RateLimitsByLimitID))
	for key := range limits.RateLimitsByLimitID {
		if key != "codex" && (limits.RateLimits == nil || limits.RateLimits.LimitID != key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		bucket := limits.RateLimitsByLimitID[key]
		for _, report := range appServerReports(acct.Ref, &bucket, now) {
			report.Def.Key = key + "." + report.Def.Key
			report.Reading.Key = report.Def.Key
			report.Def.Label = key + " · " + report.Def.Label
			if report.Def.Validate() == nil {
				reports = append(reports, report)
			}
		}
	}
	if usageErr == nil && usage.Summary.LifetimeTokens != nil && *usage.Summary.LifetimeTokens >= 0 {
		used := float64(*usage.Summary.LifetimeTokens)
		def := meter.Def{Key: "lifetime_tokens", Label: "Account lifetime tokens", Unit: meter.UnitTokens, ResetKind: meter.ResetNever, Supplemental: true}
		reports = append(reports, agentlink.MeterReport{Account: acct.Ref, Def: def, Reading: meter.Reading{Key: def.Key, Used: &used, CapturedAt: now, Source: meter.SourceAppServer}})
	}
	return reports, acct, nil
}

// appClient speaks newline-delimited JSON-RPC to one codex app-server process.
type appClient struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	nextID int
}

// appServerPath finds the official binary on PATH first, then the copy the
// ChatGPT desktop app ships. Ops staff who only installed the app never put a
// codex CLI on PATH, and a launchd service inherits a minimal PATH anyway.
func appServerPath() (string, error) {
	return findAppServer(appServerCandidates())
}

// BinaryPath reports the official binary the agent would use for rate limits.
func BinaryPath() (string, error) { return appServerPath() }

func findAppServer(candidates []string) (string, error) {
	if path, err := exec.LookPath(appServerBin); err == nil {
		return path, nil
	}
	for _, path := range candidates {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, nil
		}
	}
	return "", errCodexNotFound
}

func appServerCandidates() []string {
	var candidates []string
	home, err := os.UserHomeDir()
	if err == nil {
		candidates = append(candidates,
			filepath.Join(home, "Applications", "ChatGPT.app", "Contents", "Resources", "codex-cli", "bin", "codex"),
			filepath.Join(home, ".local", "bin", "codex"),
			filepath.Join(home, ".npm-global", "bin", "codex"),
			filepath.Join(home, ".volta", "bin", "codex"),
			filepath.Join(home, ".bun", "bin", "codex"),
		)
		if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin", "codex")); err == nil {
			candidates = append(candidates, matches...)
		}
	}
	return append(candidates,
		"/opt/homebrew/bin/codex",
		"/usr/local/bin/codex",
		"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex",
	)
}

func startAppServer(ctx context.Context) (*appClient, error) {
	path, err := appServerPath()
	if err != nil {
		return nil, errCodexNotFound
	}
	// #nosec G204 -- path is the codex binary resolved from PATH or a fixed
	// desktop-app location.
	cmd := exec.CommandContext(ctx, path, appServerBinID)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("opening codex app-server stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("opening codex app-server stdout: %w", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting codex app-server: %w", err)
	}
	return &appClient{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 1<<20),
	}, nil
}

func (c *appClient) close() {
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_ = c.cmd.Wait()
}

func (c *appClient) initialize(ctx context.Context) error {
	params := map[string]any{
		"clientInfo": map[string]any{
			"name":    version.AgentBinary,
			"version": version.Version,
		},
		"capabilities": map[string]any{"experimentalApi": true},
	}
	if err := c.call(ctx, "initialize", params, nil); err != nil {
		return err
	}
	return c.notify(ctx, "initialized")
}

func (c *appClient) readAccount(ctx context.Context) (*agentlink.DiscoveredAccount, error) {
	var response struct {
		Account *struct {
			Type             string `json:"type"`
			Email            string `json:"email"`
			PlanType         string `json:"planType"`
			ChatGPTAccountID string `json:"chatgptAccountId"`
		} `json:"account"`
		WorkspaceRouting *struct {
			ChatGPTAccountID string `json:"chatgptAccountId"`
		} `json:"workspaceRouting"`
	}
	if err := c.call(ctx, "account/read", map[string]any{"refreshToken": false}, &response); err != nil {
		return nil, err
	}
	if response.Account == nil || response.Account.Type != "chatgpt" {
		return nil, nil
	}

	accountID := response.Account.ChatGPTAccountID
	if response.WorkspaceRouting != nil && response.WorkspaceRouting.ChatGPTAccountID != "" {
		accountID = response.WorkspaceRouting.ChatGPTAccountID
	}
	if accountID == "" {
		email := strings.ToLower(strings.TrimSpace(response.Account.Email))
		if email == "" {
			return nil, nil
		}
		accountID = "email:" + email
	}
	return discoveredAccount(accountID, response.Account.Email, response.Account.PlanType), nil
}

type appRateLimitResponse struct {
	RateLimits          *appRateLimits           `json:"rateLimits"`
	RateLimitsByLimitID map[string]appRateLimits `json:"rateLimitsByLimitId"`
	AccountID           string                   `json:"accountId"`
}

type appRateLimits struct {
	LimitID   string              `json:"limitId"`
	Primary   *appRateLimitWindow `json:"primary"`
	Secondary *appRateLimitWindow `json:"secondary"`
	Credits   *appCredits         `json:"credits"`
}

type appRateLimitWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int     `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"`
}

// appCredits mirrors rolloutCredits (camelCase on the app-server protocol).
type appCredits struct {
	HasCredits bool    `json:"hasCredits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance"`
}

func (c *appClient) readRateLimits(ctx context.Context) (*appRateLimitResponse, error) {
	var response appRateLimitResponse
	if err := c.call(ctx, "account/rateLimits/read", map[string]any{"excludeResetCreditDetails": true}, &response); err != nil {
		return nil, err
	}
	if response.RateLimits == nil {
		if limits, ok := response.RateLimitsByLimitID["codex"]; ok {
			response.RateLimits = &limits
		}
	}
	return &response, nil
}

func appServerReports(ref agentlink.AccountRef, limits *appRateLimits, capturedAt time.Time) []agentlink.MeterReport {
	if limits == nil {
		return nil
	}
	var reports []agentlink.MeterReport
	appendWindow := func(key string, window *appRateLimitWindow) {
		if window == nil || window.UsedPercent == nil {
			return
		}
		used := *window.UsedPercent
		limit := 100.0
		var resetsAt *time.Time
		if window.ResetsAt != nil && *window.ResetsAt > 0 {
			t := time.Unix(*window.ResetsAt, 0).UTC()
			resetsAt = &t
		}
		reports = append(reports, agentlink.MeterReport{
			Account: ref,
			Def:     windowMeterDef(key, window.WindowDurationMins),
			Reading: meter.Reading{
				Key:        key,
				Used:       &used,
				Limit:      &limit,
				ResetsAt:   resetsAt,
				CapturedAt: capturedAt,
				Source:     meter.SourceAppServer,
			},
		})
	}
	appendWindow("primary", limits.Primary)
	appendWindow("secondary", limits.Secondary)

	if credits := limits.Credits; credits != nil && credits.HasCredits && !credits.Unlimited && credits.Balance != nil {
		if balance, err := strconv.ParseFloat(*credits.Balance, 64); err == nil {
			reports = append(reports, agentlink.MeterReport{
				Account: ref,
				Def:     creditsMeterDef(),
				Reading: meter.Reading{
					Key:        "credits",
					Remaining:  &balance,
					CapturedAt: capturedAt,
					Source:     meter.SourceAppServer,
				},
			})
		}
	}
	return reports
}

func (c *appClient) call(ctx context.Context, method string, params any, result any) error {
	switch method {
	case "initialize", "account/read", "account/rateLimits/read", "account/usage/read":
	default:
		return errors.New("unsupported monitoring RPC")
	}
	c.nextID++
	id := c.nextID
	request := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		request["params"] = params
	}
	if err := c.write(request); err != nil {
		return err
	}

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("codex app-server %s: %w", method, err)
		}
		line, err := c.readLine()
		if err != nil {
			return fmt.Errorf("codex app-server %s: %w", method, err)
		}
		var response struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &response); err != nil {
			continue // notifications and non-JSON diagnostics are ignored
		}
		if !sameID(response.ID, id) {
			continue
		}
		if response.Error != nil {
			return fmt.Errorf("codex app-server %s: %s", method, response.Error.Message)
		}
		if result == nil {
			return nil
		}
		if len(response.Result) == 0 || string(response.Result) == "null" {
			return fmt.Errorf("codex app-server %s: empty result", method)
		}
		if err := json.Unmarshal(response.Result, result); err != nil {
			return fmt.Errorf("decoding codex app-server %s result: %w", method, err)
		}
		return nil
	}
}

func (c *appClient) notify(ctx context.Context, method string) error {
	if method != "initialized" {
		return errors.New("unsupported monitoring notification")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("codex app-server %s: %w", method, err)
	}
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method})
}

func (c *appClient) write(message any) error {
	encoded, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encoding codex app-server request: %w", err)
	}
	encoded = append(encoded, '\n')
	if _, err := c.stdin.Write(encoded); err != nil {
		return fmt.Errorf("writing to codex app-server: %w", err)
	}
	return nil
}

func (c *appClient) readLine() ([]byte, error) {
	for {
		line, err := c.stdout.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return trimmed, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading codex app-server output: %w", err)
		}
	}
}

func sameID(raw json.RawMessage, id int) bool {
	if len(raw) == 0 {
		return false
	}
	var number int
	if err := json.Unmarshal(raw, &number); err == nil {
		return number == id
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text == strconv.Itoa(id)
	}
	return false
}

// SPDX-License-Identifier: SUL-1.0

package antigravity

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

// The Antigravity client runs a local language server that exposes the same
// quota summary the CLI's status line shows. Reading it needs no CLI: while
// the client is running and signed in, the agent can ask it directly.
//
// Requests stay on the loopback interface. The client's CSRF token and the
// responses never leave the machine; only meter readings reach the hub.
const (
	localPollInterval = 15 * time.Minute
	localFreshFor     = 30 * time.Minute
	localCacheTTL     = 2 * time.Minute
	localTimeout      = 8 * time.Second
	localMaxResponse  = 1 << 20

	quotaSummaryPath = "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary"
	userStatusPath   = "/exa.language_server_pb.LanguageServerService/GetUserStatus"
)

var (
	errClientNotRunning = errors.New("the Antigravity client is not running")
	errClientNoToken    = errors.New("the Antigravity client's local CSRF token is unavailable")
)

var _ harness.Poller = (*Harness)(nil)

// localHTTPClient trusts the client's self-signed loopback certificate.
// Redirects are refused so a request cannot leave 127.0.0.1.
var localHTTPClient = &http.Client{
	Timeout: localTimeout,
	Transport: &http.Transport{
		Proxy:             nil,
		ForceAttemptHTTP2: false,
		//nolint:gosec // the Antigravity language server serves a self-signed certificate on loopback only
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// localSnapshot is one read of the running client's quota.
type localSnapshot struct {
	Email     string
	Plan      string
	Buckets   []localBucket
	FetchedAt time.Time
}

type localBucket struct {
	Key       string
	Remaining *float64
	Reset     *time.Time
}

// PollInterval is the cadence for local client reads.
func (h *Harness) PollInterval() time.Duration { return localPollInterval }

// LastPoll is called by the agent scan loop after Poll.
func (h *Harness) LastPoll() *agentlink.PollStatus { return h.lastPoll }

// Poll prefers a recent status line, then the signed-in CLI, then the desktop.
func (h *Harness) Poll(ctx context.Context, cfg agentlink.AgentConfig) ([]agentlink.MeterReport, error) {
	h.lastPoll = nil
	if ctx == nil {
		ctx = context.Background()
	}
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return nil, fmt.Errorf("reading local sharing settings: %w", err)
	}
	if !hasProviderGrant(grants) {
		return nil, nil
	}
	now := time.Now()
	allowed := make(map[agentlink.AccountRef]bool)
	allFresh := true
	for _, a := range cfg.Accounts {
		if a.Ref.ProviderID == ID && a.Ref.ExternalID != "" && a.Status == "active" && grants.Allows(a.Ref, now) {
			allowed[a.Ref] = true
			allFresh = allFresh && h.statuslineFresh(a.Ref, now)
		}
	}
	if allFresh {
		return nil, nil
	}
	path, email, reason := cliAccount(ctx)
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: email}
	if allowed[ref] {
		if h.statuslineFresh(ref, time.Now()) {
			return nil, nil
		}
		snap, errCode := cliUsage(ctx, path, email)
		if errCode == "" {
			if h.statuslineFresh(ref, time.Now()) {
				return nil, nil
			}
			h.lastPoll = &agentlink.PollStatus{At: snap.FetchedAt, Result: "cli"}
			return localReports(ref, snap), nil
		}
		reason = errCode
	} else if email != "" {
		reason = "account_unavailable"
	}
	snap, err := h.localSnapshot(ctx)
	ref.ExternalID = snap.Email
	if err == nil && allowed[ref] {
		if h.statuslineFresh(ref, time.Now()) {
			return nil, nil
		}
		if reports := localReports(ref, snap); len(reports) > 0 {
			h.lastPoll = &agentlink.PollStatus{At: snap.FetchedAt.UTC(), Result: "desktop"}
			return reports, nil
		}
	}
	if reason == "cli_missing" && !errors.Is(err, errClientNotRunning) {
		reason = "desktop_failed"
	}
	h.lastPoll = &agentlink.PollStatus{At: time.Now().UTC(), Result: reason}
	return nil, errors.New("no authorized Antigravity quota available")
}

func (h *Harness) localSnapshot(ctx context.Context) (localSnapshot, error) {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	if !h.probeAt.IsZero() && time.Since(h.probeAt) < localCacheTTL {
		return h.probeSnap, h.probeErr
	}
	snap, err := probeLocal(ctx)
	h.probeAt, h.probeSnap, h.probeErr = time.Now(), snap, err
	return snap, err
}

func hasProviderGrant(grants sharing.Set) bool {
	for ref := range grants {
		if ref.ProviderID == ID {
			return true
		}
	}
	return false
}

// hasAllLocalGrant reports the provider-wide grant a reporting install
// writes. sharing.Set.Allows deliberately rejects the wildcard reference, so
// it cannot be used for this check.
func hasAllLocalGrant(grants sharing.Set) bool {
	_, ok := grants[agentlink.AccountRef{ProviderID: ID, ExternalID: sharing.AllLocalAccounts}]
	return ok
}

func (h *Harness) statuslineFresh(ref agentlink.AccountRef, now time.Time) bool {
	info, err := os.Stat(h.snapshotPath(ref))
	return err == nil && now.Sub(info.ModTime()) < localFreshFor
}

func localReports(ref agentlink.AccountRef, snap localSnapshot) []agentlink.MeterReport {
	reports := make([]agentlink.MeterReport, 0, len(snap.Buckets))
	for _, b := range snap.Buckets {
		def := meter.Def{Key: b.Key, Label: b.Key, Unit: meter.UnitPercent, ResetKind: meter.ResetFixed}
		remaining, limit := *b.Remaining*100, 100.0
		reading := meter.Reading{
			Key: b.Key, Remaining: &remaining, Limit: &limit, ResetsAt: b.Reset,
			CapturedAt: snap.FetchedAt.UTC(), Source: meter.SourceAPI,
		}
		if def.Validate() != nil || reading.Validate(def) != nil {
			continue
		}
		reports = append(reports, agentlink.MeterReport{Account: ref, Def: def, Reading: reading})
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].Def.Key < reports[j].Def.Key })
	return reports
}

// LocalStatus is the state of the running client's local quota API. It never
// includes the CSRF token.
type LocalStatus struct {
	Running bool
	PID     int
	Ports   int
	Token   bool
	Email   string
	Plan    string
	Windows int
	Error   string
}

// DiagnoseLocal reports what the local client exposes. With fetch it also
// reads the quota; without it only the process and token are inspected.
func DiagnoseLocal(ctx context.Context, fetch bool) LocalStatus {
	var status LocalStatus
	processes, err := antigravityProcesses(ctx)
	if err != nil {
		status.Error = err.Error()
		return status
	}
	if len(processes) == 0 {
		status.Error = errClientNotRunning.Error()
		return status
	}
	status.Running, status.PID = true, processes[0].PID
	for _, p := range processes {
		if p.CSRFToken != "" {
			status.Token = true
		}
		ports, err := processPorts(ctx, p.PID)
		if err == nil {
			status.Ports += len(ports)
		}
	}
	if !fetch {
		return status
	}
	snap, err := probeLocal(ctx)
	if err != nil {
		status.Error = err.Error()
		return status
	}
	status.Email, status.Plan, status.Windows = snap.Email, snap.Plan, len(snap.Buckets)
	return status
}

type localProcess struct {
	PID                int
	Command            string
	CSRFToken          string
	ExtensionPort      int
	ExtensionCSRFToken string
}

func antigravityProcesses(ctx context.Context) ([]localProcess, error) {
	out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	return parseAntigravityProcesses(string(out)), nil
}

func parseAntigravityProcesses(output string) []localProcess {
	var processes []localProcess
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		space := strings.IndexByte(trimmed, ' ')
		if space <= 0 {
			continue
		}
		pid, err := strconv.Atoi(trimmed[:space])
		if err != nil {
			continue
		}
		command := strings.TrimSpace(trimmed[space+1:])
		lower := strings.ToLower(command)
		if !isLanguageServer(lower) || !isAntigravityCommand(lower) {
			continue
		}
		processes = append(processes, localProcess{
			PID:                pid,
			Command:            command,
			CSRFToken:          flagValue(command, "--csrf_token"),
			ExtensionPort:      flagInt(command, "--extension_server_port"),
			ExtensionCSRFToken: flagValue(command, "--extension_server_csrf_token"),
		})
	}
	return processes
}

func isLanguageServer(lower string) bool {
	return strings.Contains(lower, "language_server") || strings.Contains(lower, "language-server")
}

func isAntigravityCommand(lower string) bool {
	return strings.Contains(lower, "antigravity") || strings.Contains(lower, "/gemini.app/") ||
		strings.Contains(lower, "\\gemini.app\\")
}

func flagValue(command, flag string) string {
	for _, field := range strings.Fields(command) {
		if value, ok := strings.CutPrefix(field, flag+"="); ok {
			return value
		}
	}
	index := strings.Index(command, flag+" ")
	if index < 0 {
		return ""
	}
	rest := strings.TrimSpace(command[index+len(flag):])
	if end := strings.IndexAny(rest, " \t"); end >= 0 {
		rest = rest[:end]
	}
	return strings.Trim(rest, `"'`)
}

func flagInt(command, flag string) int {
	value, err := strconv.Atoi(flagValue(command, flag))
	if err != nil {
		return 0
	}
	return value
}

func processPorts(ctx context.Context, pid int) ([]int, error) {
	var lastErr error
	for _, path := range []string{"/usr/sbin/lsof", "/usr/bin/lsof"} {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		out, err := exec.CommandContext(ctx, path, "-nP", "-iTCP", "-sTCP:LISTEN", "-a", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // fixed lsof path and own PID
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				lastErr = fmt.Errorf("%w: no listening port yet", errClientNotRunning)
				continue
			}
			lastErr = fmt.Errorf("listing client ports: %w", err)
			continue
		}
		if ports := parseLsofPorts(string(out)); len(ports) > 0 {
			return ports, nil
		}
		lastErr = fmt.Errorf("%w: no listening port yet", errClientNotRunning)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: lsof is unavailable", errClientNotRunning)
	}
	return nil, lastErr
}

var lsofPort = regexp.MustCompile(`:(\d+)\s+\(LISTEN\)`)

func parseLsofPorts(output string) []int {
	var ports []int
	for _, match := range lsofPort.FindAllStringSubmatch(output, -1) {
		port, err := strconv.Atoi(match[1])
		if err == nil && port > 0 && port <= 65535 {
			ports = append(ports, port)
		}
	}
	return ports
}

type localEndpoint struct {
	Scheme string
	Port   int
	Token  string
}

func probeLocal(ctx context.Context) (localSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*localTimeout)
	defer cancel()
	processes, err := antigravityProcesses(ctx)
	if err != nil {
		return localSnapshot{}, err
	}
	if len(processes) == 0 {
		return localSnapshot{}, errClientNotRunning
	}
	var firstErr error
	for _, process := range processes {
		ports, err := processPorts(ctx, process.PID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, endpoint := range endpoints(process, ports) {
			snap, err := fetchLocalSnapshot(ctx, endpoint)
			if err == nil {
				return snap, nil
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr == nil {
		firstErr = errClientNoToken
	}
	return localSnapshot{}, firstErr
}

func endpoints(process localProcess, ports []int) []localEndpoint {
	schemes := []string{"https"}
	if runtime.GOOS != "darwin" {
		// Foundation on Linux cannot trust the self-signed certificate, but Go can.
		schemes = []string{"https", "http"}
	}
	var endpoints []localEndpoint
	if process.CSRFToken != "" {
		for _, port := range ports {
			for _, scheme := range schemes {
				endpoints = append(endpoints, localEndpoint{Scheme: scheme, Port: port, Token: process.CSRFToken})
			}
		}
	}
	seen := map[string]bool{}
	for _, token := range []string{process.ExtensionCSRFToken, process.CSRFToken} {
		if process.ExtensionPort <= 0 || token == "" || seen[token] {
			continue
		}
		seen[token] = true
		endpoints = append(endpoints, localEndpoint{Scheme: "http", Port: process.ExtensionPort, Token: token})
	}
	return endpoints
}

func fetchLocalSnapshot(ctx context.Context, endpoint localEndpoint) (localSnapshot, error) {
	body, err := postLocal(ctx, endpoint, quotaSummaryPath, `{"forceRefresh":true}`)
	if err != nil {
		return localSnapshot{}, err
	}
	buckets, err := parseQuotaSummary(body)
	if err != nil {
		return localSnapshot{}, err
	}
	if len(buckets) == 0 {
		return localSnapshot{}, errors.New("the Antigravity client reported no usable quota buckets")
	}
	identity, err := postLocal(ctx, endpoint, userStatusPath, `{"metadata":{"ideName":"antigravity","extensionName":"antigravity","ideVersion":"unknown","locale":"en"}}`)
	if err != nil {
		return localSnapshot{}, err
	}
	email, plan, err := parseIdentity(identity)
	if err != nil {
		return localSnapshot{}, err
	}
	if email == "" {
		return localSnapshot{}, errors.New("the Antigravity client did not report a signed-in account")
	}
	return localSnapshot{Email: strings.ToLower(email), Plan: plan, Buckets: buckets, FetchedAt: time.Now()}, nil
}

func postLocal(ctx context.Context, endpoint localEndpoint, path, body string) ([]byte, error) {
	url := fmt.Sprintf("%s://127.0.0.1:%d%s", endpoint.Scheme, endpoint.Port, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader([]byte(body)))
	if err != nil {
		return nil, fmt.Errorf("building local client request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("X-Codeium-Csrf-Token", endpoint.Token)
	response, err := localHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking the Antigravity client: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, localMaxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("reading the Antigravity client response: %w", err)
	}
	if len(data) > localMaxResponse {
		return nil, errors.New("the Antigravity client response is too large")
	}
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return nil, errors.New("the Antigravity client session is not signed in")
		}
		return nil, fmt.Errorf("the Antigravity client returned HTTP %d", response.StatusCode)
	}
	return data, nil
}

type quotaSummaryResponse struct {
	Code        json.RawMessage `json:"code"`
	Message     string          `json:"message"`
	Response    *quotaPayload   `json:"response"`
	Summary     *quotaPayload   `json:"summary"`
	Description string          `json:"description"`
	Groups      []quotaGroup    `json:"groups"`
}

type quotaPayload struct {
	Groups []quotaGroup `json:"groups"`
}

type quotaGroup struct {
	DisplayName string        `json:"displayName"`
	Name        string        `json:"name"`
	Buckets     []quotaBucket `json:"buckets"`
}

type quotaBucket struct {
	BucketID          string          `json:"bucketId"`
	ID                string          `json:"id"`
	DisplayName       string          `json:"displayName"`
	Name              string          `json:"name"`
	Disabled          bool            `json:"disabled"`
	RemainingFraction *float64        `json:"remainingFraction"`
	Remaining         json.RawMessage `json:"remaining"`
	ResetTime         json.RawMessage `json:"resetTime"`
}

func parseQuotaSummary(data []byte) ([]localBucket, error) {
	var response quotaSummaryResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, errors.New("invalid Antigravity quota summary")
	}
	if err := responseCode(response.Code); err != nil {
		return nil, err
	}
	payloads := []*quotaPayload{response.Response, response.Summary}
	for _, payload := range payloads {
		if payload != nil && len(payload.Groups) > 0 {
			return summaryBuckets(payload.Groups), nil
		}
	}
	return summaryBuckets(response.Groups), nil
}

func summaryBuckets(groups []quotaGroup) []localBucket {
	var buckets []localBucket
	for _, group := range groups {
		for _, bucket := range group.Buckets {
			if bucket.Disabled {
				continue
			}
			fraction := bucket.RemainingFraction
			if fraction == nil && len(bucket.Remaining) > 0 {
				var remaining struct {
					RemainingFraction *float64 `json:"remainingFraction"`
					Case              string   `json:"case"`
					Value             *float64 `json:"value"`
				}
				if json.Unmarshal(bucket.Remaining, &remaining) == nil && remaining.Case == "remainingFraction" {
					fraction = remaining.Value
				}
			}
			if fraction == nil || *fraction < 0 || *fraction > 1 {
				continue
			}
			key := bucketKey(bucket.BucketID, bucket.ID)
			if key == "" {
				continue
			}
			buckets = append(buckets, localBucket{Key: key, Remaining: fraction, Reset: parseResetTime(bucket.ResetTime)})
		}
	}
	return buckets
}

func bucketKey(ids ...string) string {
	var id string
	for _, candidate := range ids {
		if strings.TrimSpace(candidate) != "" {
			id = strings.TrimSpace(candidate)
			break
		}
	}
	key := strings.ToLower(id)
	key = strings.ReplaceAll(key, "_", "-")
	key = strings.ReplaceAll(key, " ", "-")
	key = strings.ReplaceAll(key, "third-party-", "3p-")
	key = strings.TrimSuffix(key, "-limit")
	return key
}

func parseResetTime(raw json.RawMessage) *time.Time {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return &at
		}
		if seconds, err := strconv.ParseFloat(text, 64); err == nil {
			at := time.Unix(int64(seconds), 0).UTC()
			return &at
		}
		return nil
	}
	var seconds float64
	if json.Unmarshal(raw, &seconds) == nil && seconds > 0 {
		at := time.Unix(int64(seconds), 0).UTC()
		return &at
	}
	return nil
}

type userStatusResponse struct {
	Code       json.RawMessage `json:"code"`
	UserStatus *struct {
		Email    string `json:"email"`
		UserTier *struct {
			Name string `json:"name"`
		} `json:"userTier"`
		PlanStatus *struct {
			PlanInfo *struct {
				PlanName        string `json:"planName"`
				PlanDisplayName string `json:"planDisplayName"`
				DisplayName     string `json:"displayName"`
			} `json:"planInfo"`
		} `json:"planStatus"`
	} `json:"userStatus"`
}

func parseIdentity(data []byte) (email, plan string, err error) {
	var response userStatusResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return "", "", errors.New("invalid Antigravity account response")
	}
	if err := responseCode(response.Code); err != nil {
		return "", "", err
	}
	if response.UserStatus == nil {
		return "", "", errors.New("the Antigravity client did not report an account")
	}
	plan = response.UserStatus.UserTier.Name
	if response.UserStatus.PlanStatus != nil && response.UserStatus.PlanStatus.PlanInfo != nil {
		info := response.UserStatus.PlanStatus.PlanInfo
		if plan == "" {
			for _, candidate := range []string{info.PlanDisplayName, info.DisplayName, info.PlanName} {
				if strings.TrimSpace(candidate) != "" {
					plan = candidate
					break
				}
			}
		}
	}
	return strings.TrimSpace(response.UserStatus.Email), strings.TrimSpace(plan), nil
}

func responseCode(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var number int
	if json.Unmarshal(raw, &number) == nil {
		if number == 0 {
			return nil
		}
		return fmt.Errorf("the Antigravity client returned code %d", number)
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "", "0", "ok", "success":
			return nil
		}
		return fmt.Errorf("the Antigravity client returned code %q", text)
	}
	return nil
}

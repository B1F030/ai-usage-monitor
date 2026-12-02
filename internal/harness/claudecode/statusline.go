// SPDX-License-Identifier: SUL-1.0

package claudecode

import (
	"bytes"
	"crypto/sha256"
	"errors"

	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

var (
	fiveHourDef = meter.Def{Key: "five_hour", Label: "5-hour limit", Unit: meter.UnitPercent, ResetKind: meter.ResetFixed, WindowMinutes: 300}
	sevenDayDef = meter.Def{Key: "seven_day", Label: "Weekly limit", Unit: meter.UnitPercent, ResetKind: meter.ResetFixed, WindowMinutes: 10080}
)

type captureWindow struct {
	UsedPercentage *float64 `json:"used_percentage"`
	ResetsAt       int64    `json:"resets_at"`
}

type statusInput struct {
	TranscriptPath string `json:"transcript_path"`
	RateLimits     *struct {
		FiveHour *captureWindow `json:"five_hour"`
		SevenDay *captureWindow `json:"seven_day"`
	} `json:"rate_limits"`
}

type capture struct {
	CapturedAt time.Time            `json:"captured_at"`
	Account    agentlink.AccountRef `json:"account"`
	FiveHour   *captureWindow       `json:"five_hour"`
	SevenDay   *captureWindow       `json:"seven_day"`
}

// RunStatusline only consumes the CLI's already available status metadata.
func RunStatusline(stdin io.Reader, stdout io.Writer, dataDir string) int {
	input, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return 0
	}
	if captureStatusline(dataDir, input) {
		fmt.Fprint(stdout, "Claude · quota recorded")
	}
	return 0
}

// findGitBash mirrors how Claude Code locates Git Bash on Windows:
// CLAUDE_CODE_GIT_BASH_PATH when it names an existing bash or sh, then the
// default Git install dirs, then bin\bash.exe of the Git install behind the
// git on PATH. A git inside the working directory is ignored, as Claude Code
// refuses executables a project placed there. It returns "" when none exists.
func findGitBash() string {
	if p := os.Getenv("CLAUDE_CODE_GIT_BASH_PATH"); p != "" && isRegularFile(p) {
		switch strings.ToLower(filepath.Base(p)) {
		case "bash.exe", "sh.exe", "bash", "sh":
			return p
		}
	}
	for _, root := range []string{`C:\Program Files\Git`, `C:\Program Files (x86)\Git`} {
		if p := filepath.Join(root, "bin", "bash.exe"); isRegularFile(p) {
			return p
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	if git, err = filepath.Abs(git); err != nil {
		return ""
	}
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, git); err == nil && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return ""
		}
	}
	// git.exe lives in <Git>\cmd or <Git>\bin; bash.exe in <Git>\bin.
	if p := filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe"); isRegularFile(p) {
		return p
	}
	return ""
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path) //nolint:gosec // fixed Git install paths, PATH lookups or the user's CLAUDE_CODE_GIT_BASH_PATH
	return err == nil && info.Mode().IsRegular()
}

// captureStatusline appends one capture line when stdin carries a valid
// rate-limit window. Every failure is silent: a statusline must never break
// the session.
func captureStatusline(dataDir string, input []byte) bool {
	var in statusInput
	if json.Unmarshal(input, &in) != nil || in.RateLimits == nil {
		return false
	}
	home := os.Getenv("AICM_AGENT_HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	h := New(home, dataDir)
	// Resolve identity at capture time, using the profile matching this
	// transcript. Only the non-secret account id is read from .claude.json.
	var identities []dirAccount
	for _, dir := range h.dirs {
		raw, err := os.ReadFile(h.configPath(dir))
		var conf claudeJSON
		if err == nil && json.Unmarshal(raw, &conf) == nil && conf.OAuthAccount != nil && conf.OAuthAccount.AccountUUID != "" {
			identities = append(identities, dirAccount{dir: dir, ref: agentlink.AccountRef{ProviderID: "claude", ExternalID: conf.OAuthAccount.AccountUUID}})
		}
	}
	ref, ok := accountForTranscript(identities, in.TranscriptPath)
	grants, err := sharing.Load(dataDir)
	now := time.Now().UTC()
	if !ok || err != nil || !grants.Allows(ref, now) {
		return false
	}
	c := capture{CapturedAt: now, Account: ref}
	if validCaptureWindow(in.RateLimits.FiveHour) {
		c.FiveHour = in.RateLimits.FiveHour
	}
	if validCaptureWindow(in.RateLimits.SevenDay) {
		c.SevenDay = in.RateLimits.SevenDay
	}
	if c.FiveHour == nil && c.SevenDay == nil {
		return false
	}
	if !bindSession(dataDir, in.TranscriptPath, ref) {
		return false
	}
	line, err := json.Marshal(c)
	if err != nil {
		return false
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return false
	}
	f, err := os.OpenFile( //nolint:gosec // the agent's own data dir
		filepath.Join(dataDir, "claude-statusline.jsonl"),
		os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck // best-effort append
	_, err = f.Write(append(line, '\n'))
	return err == nil
}

// A transcript first observed under one login cannot later be attributed
// to a different login, even when both use the same configuration directory.
func bindSession(dir, transcript string, ref agentlink.AccountRef) bool {
	root := filepath.Join(dir, "claude-sessions")
	if err := os.MkdirAll(root, 0700); err != nil {
		return false
	}
	path := filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.Clean(transcript)))))
	identity := fmt.Sprintf("%x", sha256.Sum256([]byte(ref.ExternalID)))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		data, err := os.ReadFile(path)
		return err == nil && string(data) == identity
	}
	if err != nil {
		return false
	}
	_, writeErr := io.WriteString(f, identity)
	closeErr := f.Close()
	return writeErr == nil && closeErr == nil
}

func validCaptureWindow(w *captureWindow) bool {
	return w != nil && w.UsedPercentage != nil && *w.UsedPercentage >= 0 &&
		*w.UsedPercentage <= 100 && w.ResetsAt > 0
}

func (h *Harness) originalPath(dir configDir) string {
	return originalPath(h.dataDir, dir)
}

func originalPath(dataDir string, dir configDir) string {
	return filepath.Join(dataDir, "claude-statuslines", fmt.Sprintf("%x.json", sha256.Sum256([]byte(dir.path))))
}
func storeOriginal(path string, original json.RawMessage) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if len(original) == 0 {
		original = json.RawMessage("null")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".original-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(original); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Install backs up each profile's own status line before installing capture.
func (h *Harness) Install(executable string) error {
	abs, err := filepath.Abs(executable)
	if err != nil {
		return fmt.Errorf("resolving agent executable: %w", err)
	}
	wrapper := wrapperCommand(abs)
	for _, dir := range h.dirs {
		path := filepath.Join(dir.path, "settings.json")
		data, err := os.ReadFile(path) //nolint:gosec // a harness config dir chosen by New
		if err != nil {
			if !os.IsNotExist(err) {
				return fmt.Errorf("reading %s: %w", path, err)
			}
			data = []byte("{}")
		}
		settings := map[string]json.RawMessage{}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &settings); err != nil {
				return fmt.Errorf("parsing %s: %w", path, err)
			}
		}
		if settings == nil {
			settings = map[string]json.RawMessage{}
		}

		var current map[string]json.RawMessage
		if raw, ok := settings["statusLine"]; ok && !isJSONNull(raw) {
			if err := json.Unmarshal(raw, &current); err != nil {
				return fmt.Errorf("parsing statusLine in %s: %w", path, err)
			}
		}
		var existingCommand string
		if raw, ok := current["command"]; ok {
			_ = json.Unmarshal(raw, &existingCommand)
		}
		// A wrapper from an earlier install is refreshed when it differs from
		// the current one (moved binary, other shell); the stored original is
		// kept.
		wrapped := isWrapperCommand(existingCommand)
		if wrapped && strings.TrimSpace(existingCommand) == wrapper {
			continue
		}

		if !wrapped {
			if err := storeOriginal(h.originalPath(dir), settings["statusLine"]); err != nil {
				return fmt.Errorf("backing up status line for %s: %w", dir.path, err)
			}
		}
		next := map[string]json.RawMessage{}
		for key, value := range current {
			next[key] = value
		}
		next["type"] = json.RawMessage(`"command"`)
		next["command"], err = json.Marshal(wrapper)
		if err != nil {
			return fmt.Errorf("encoding statusLine for %s: %w", path, err)
		}
		encoded, err := json.Marshal(next)
		if err != nil {
			return fmt.Errorf("encoding statusLine for %s: %w", path, err)
		}
		settings["statusLine"] = encoded
		out, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return fmt.Errorf("encoding %s: %w", path, err)
		}
		out = append(out, '\n')
		mode := os.FileMode(0o600)
		if info, statErr := os.Stat(path); statErr == nil {
			mode = info.Mode().Perm()
		}
		if err := os.WriteFile(path, out, mode); err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
	}
	return nil
}

// Uninstall restores the statusLine object Install stored, or removes the key
// when there was none.
func (h *Harness) Uninstall() error {
	return h.restoreStatuslines(func(command string) []string {
		if isWrapperCommand(command) {
			return []string{h.dataDir}
		}
		return nil
	}, false)
}

// RestoreAgentStatuslines removes only wrappers from the supplied installations.
// A partially removed installation can still leave the wrapper without a backup.
func RestoreAgentStatuslines(home string, dataForExecutable func(string) (string, bool), fallbacks []string) error {
	h := New(home, "")
	for _, path := range []string{filepath.Join(home, ".claude"), filepath.Join(home, ".config", "claude")} {
		if !slices.ContainsFunc(h.dirs, func(dir configDir) bool { return dir.path == path }) {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				h.dirs = append(h.dirs, configDir{path: path, defaultDir: true})
			}
		}
	}
	return h.restoreStatuslines(func(command string) []string {
		input, ok := strings.CutSuffix(command, " statusline")
		if !ok {
			return nil
		}
		input = strings.TrimSpace(strings.TrimPrefix(input, "&"))
		var executable string
		if strings.HasPrefix(input, "'") && strings.HasSuffix(input, "'") {
			executable = strings.ReplaceAll(strings.Trim(input, "'"), `'\''`, "'")
			if runtime.GOOS == "windows" && strings.HasPrefix(command, "&") {
				executable = strings.ReplaceAll(executable, "''", "'")
			}
		} else {
			executable = strings.Trim(input, `"`)
		}
		executable = filepath.FromSlash(executable)
		dataDir, owned := dataForExecutable(executable)
		quoted := "'" + strings.ReplaceAll(executable, "'", `'\''`) + "' statusline"
		if owned && (command == wrapperCommand(executable) || runtime.GOOS != "windows" && command == quoted ||
			runtime.GOOS == "windows" && (command == windowsWrapperCommand(executable, true) || command == windowsWrapperCommand(executable, false))) {
			return append([]string{dataDir}, fallbacks...)
		}
		return nil
	}, true)
}

func (h *Harness) restoreStatuslines(backupsFor func(string) []string, removeMissingBackup bool) error {
	for _, dir := range h.dirs {
		path := filepath.Join(dir.path, "settings.json")
		data, err := os.ReadFile(path) //nolint:gosec // a harness config dir chosen by New
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("reading %s: %w", path, err)
		}
		settings := map[string]json.RawMessage{}
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &settings); err != nil {
				return fmt.Errorf("parsing %s: %w", path, err)
			}
		}
		if settings == nil {
			settings = map[string]json.RawMessage{}
		}
		var current struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(settings["statusLine"], &current) != nil {
			continue
		}
		dirs := backupsFor(strings.TrimSpace(current.Command))
		if len(dirs) == 0 {
			continue
		}
		backup, err := h.readStatuslineBackup(dir, dirs)
		if err != nil {
			return err
		}
		if len(backup) == 0 && !removeMissingBackup {
			continue
		}
		if len(backup) == 0 || isJSONNull(backup) {
			delete(settings, "statusLine")
		} else {
			settings["statusLine"] = backup
		}
		out, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return fmt.Errorf("encoding %s: %w", path, err)
		}
		out = append(out, '\n')
		mode := os.FileMode(0o600)
		if info, statErr := os.Stat(path); statErr == nil {
			mode = info.Mode().Perm()
		}
		if err := os.WriteFile(path, out, mode); err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
	}
	return nil
}

func (h *Harness) readStatuslineBackup(dir configDir, dataDirs []string) (json.RawMessage, error) {
	for _, dataDir := range dataDirs {
		backup, err := os.ReadFile(originalPath(dataDir, dir))
		if errors.Is(err, os.ErrNotExist) && len(h.dirs) == 1 {
			backup, err = os.ReadFile(filepath.Join(dataDir, "statusline.json"))
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !json.Valid(backup) {
			return nil, errors.New("invalid saved status line")
		}
		return backup, nil
	}
	return nil, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func isWrapperCommand(command string) bool {
	exe, ok := strings.CutSuffix(strings.TrimSpace(command), " statusline")
	if !ok {
		return false
	}
	// Drop PowerShell's call operator and either shell's quotes.
	exe = strings.Trim(strings.TrimSpace(strings.TrimPrefix(exe, "&")), `"'`)
	base := exe[strings.LastIndexAny(exe, `/\`)+1:]
	base = strings.TrimSuffix(base, ".exe")
	return base == version.AgentBinary || base == version.AgentDataDir || base == version.LegacyAgentBinary || base == "aicm-agent"
}

// wrapperCommand is the statusLine command Install writes for the agent at
// abs.
func wrapperCommand(abs string) string {
	if runtime.GOOS != "windows" {
		return shellQuote(abs) + " statusline"
	}
	return windowsWrapperCommand(abs, findGitBash() != "")
}

// windowsShellSpecial holds the characters that keep a forward-slash path
// from being a plain word in both Git Bash and PowerShell. PowerShell also
// treats typographic quotes as quotes.
const windowsShellSpecial = " \t\r\n'\"`$!*?()[]{};&|<>#~@,%^=+‘’‚‛“”„"

// windowsWrapperCommand writes the path with forward slashes, which Git Bash
// and PowerShell both run unquoted. A path that needs quoting is quoted for
// the shell Claude Code picks: Git Bash when installed, else PowerShell.
func windowsWrapperCommand(abs string, gitBash bool) string {
	path := strings.ReplaceAll(abs, `\`, "/")
	switch {
	case !strings.ContainsAny(path, windowsShellSpecial):
		return path + " statusline"
	case gitBash:
		return "'" + strings.ReplaceAll(path, "'", `'\''`) + "' statusline"
	default:
		return "& " + powerShellQuote(path) + " statusline"
	}
}

// powerShellQuote single-quotes s for PowerShell, doubling every character
// PowerShell reads as a single quote.
func powerShellQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		if strings.ContainsRune("'‘’‚‛", r) {
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// shellQuote quotes an executable path for sh.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"\\$`!*?()[]{};&|<>#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// scanStatusline emits meter reports for new spool lines.
func (h *Harness) scanStatusline(cursors harness.Cursors, batch *harness.Batch) error {
	path := h.spoolPath()
	prev, ok := cursors[path]
	cursor, found, err := scanFile(path, cursorOrNil(prev, ok), func(line []byte) {
		var c capture
		if json.Unmarshal(line, &c) != nil || c.CapturedAt.IsZero() {
			return
		}
		ref := c.Account
		if ref.ProviderID != "claude" || ref.ExternalID == "" {
			return
		}
		if report, ok := meterReportFor(ref, fiveHourDef, c.CapturedAt, c.FiveHour); ok {
			batch.Meters = append(batch.Meters, report)
		}
		if report, ok := meterReportFor(ref, sevenDayDef, c.CapturedAt, c.SevenDay); ok {
			batch.Meters = append(batch.Meters, report)
		}
	})
	if err != nil {
		return fmt.Errorf("reading statusline spool: %w", err)
	}
	if found {
		batch.Cursors[path] = cursor
	}
	return nil
}

func accountForTranscript(accounts []dirAccount, transcript string) (agentlink.AccountRef, bool) {
	if transcript == "" {
		return agentlink.AccountRef{}, false
	}
	clean := filepath.Clean(transcript)
	var ref agentlink.AccountRef
	best := -1
	for _, acct := range accounts {
		rel, err := filepath.Rel(acct.dir.path, clean)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(acct.dir.path) > best {
			best = len(acct.dir.path)
			ref = acct.ref
		}
	}
	return ref, best >= 0
}

func meterReportFor(ref agentlink.AccountRef, def meter.Def, capturedAt time.Time, w *captureWindow) (agentlink.MeterReport, bool) {
	if !validCaptureWindow(w) || w.UsedPercentage == nil {
		return agentlink.MeterReport{}, false
	}
	used := *w.UsedPercentage
	limit := 100.0
	resets := time.Unix(w.ResetsAt, 0).UTC()
	reading := meter.Reading{
		Key:        def.Key,
		Used:       &used,
		Limit:      &limit,
		ResetsAt:   &resets,
		CapturedAt: capturedAt,
		Source:     meter.SourceStatusline,
	}
	if err := reading.Validate(def); err != nil {
		return agentlink.MeterReport{}, false
	}
	return agentlink.MeterReport{Account: ref, Def: def, Reading: reading}, true
}

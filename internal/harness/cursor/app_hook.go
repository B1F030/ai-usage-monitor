// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const (
	appUsageFile    = "cursor-app-usage.json"
	maxHookEvent    = 4 << 10
	maxAppConfig    = 1 << 20
	appEventMaxAge  = 30 * time.Minute
	appEventUpdated = "usage_updated"
)

type appHook struct {
	ID         string   `json:"id"`
	Enabled    bool     `json:"enabled"`
	Event      string   `json:"event"`
	Provider   string   `json:"provider"`
	Executable string   `json:"executable"`
	Arguments  []string `json:"arguments"`
}

func hookID(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return fmt.Sprintf("aum-cursor-%x", sum[:8])
}

func codexBarConfigPath() (string, error) {
	if explicit := os.Getenv("CODEXBAR_CONFIG"); explicit != "" {
		if !filepath.IsAbs(explicit) {
			return "", errors.New("CODEXBAR_CONFIG must be an absolute path")
		}
		return filepath.Clean(explicit), nil
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "codexbar", "config.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory: %w", err)
	}
	modern := filepath.Join(home, ".config", "codexbar", "config.json")
	if _, err := os.Lstat(modern); err == nil || !errors.Is(err, os.ErrNotExist) {
		return modern, nil
	}
	legacy := filepath.Join(home, ".codexbar", "config.json")
	if _, err := os.Lstat(legacy); err == nil || !errors.Is(err, os.ErrNotExist) {
		return legacy, nil
	}
	return modern, nil
}

// EnableAppHook adds an explicitly authorized Cursor-only callback to the local app configuration.
func EnableAppHook(dir, executable string) error {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(executable) {
		return errors.New("the Agent profile and executable must have absolute paths")
	}
	previous, err := loadSettings(dir)
	if err != nil {
		return err
	}
	path := previous.HookConfig
	if path == "" {
		path, err = codexBarConfigPath()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("creating the CodexBar configuration directory: %w", err)
	}
	if err := saveSettings(dir, settings{HookConfig: path}); err != nil {
		return err
	}
	if err := updateAppHooks(path, dir, executable); err != nil {
		return errors.Join(err, saveSettings(dir, previous))
	}
	return nil
}

// RemoveAppHook removes only the rule registered for this Agent profile.
func RemoveAppHook(dir string) error {
	value, err := loadSettings(dir)
	if err != nil || value.HookConfig == "" {
		return err
	}
	return updateAppHooks(value.HookConfig, dir, "")
}

func updateAppHooks(path, dir, executable string) error {
	original, err := readRegular(path, maxAppConfig)
	if errors.Is(err, os.ErrNotExist) && executable == "" {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var config, hooks map[string]json.RawMessage
	if len(original) == 0 {
		config = map[string]json.RawMessage{"version": json.RawMessage(`1`)}
	} else if json.Unmarshal(original, &config) != nil || config == nil {
		return errors.New("CodexBar configuration is not a JSON object")
	}
	if raw := config["hooks"]; len(raw) != 0 && json.Unmarshal(raw, &hooks) != nil {
		return errors.New("invalid CodexBar hooks configuration")
	}
	if hooks == nil {
		hooks = make(map[string]json.RawMessage)
	}
	var enabled bool
	var events []json.RawMessage
	if raw := hooks["enabled"]; len(raw) != 0 && json.Unmarshal(raw, &enabled) != nil {
		return errors.New("invalid CodexBar hook enablement")
	}
	if raw := hooks["events"]; len(raw) != 0 && json.Unmarshal(raw, &events) != nil {
		return errors.New("invalid CodexBar hook rules")
	}
	kept := make([]json.RawMessage, 0, len(events)+1)
	for _, raw := range events {
		var hook appHook
		if json.Unmarshal(raw, &hook) != nil {
			return errors.New("invalid CodexBar hook rule")
		}
		if hook.ID == hookID(dir) && hook.Provider == ID && hook.Event == appEventUpdated &&
			len(hook.Arguments) == 2 && hook.Arguments[0] == "cursor-hook" && hook.Arguments[1] == dir {
			continue
		}
		if executable != "" && hook.ID == hookID(dir) {
			return errors.New("another CodexBar hook already uses this rule ID")
		}
		if executable != "" && !enabled && hook.Enabled {
			return errors.New("CodexBar hooks are paused with other enabled rules; review them in Settings → Hooks before enabling Cursor reporting")
		}
		kept = append(kept, raw)
	}
	if executable == "" && len(kept) == len(events) {
		return nil
	}
	if executable != "" {
		if len(kept) >= 32 {
			return errors.New("CodexBar already has the maximum of 32 hook rules")
		}
		raw, err := json.Marshal(appHook{hookID(dir), true, appEventUpdated, ID, executable, []string{"cursor-hook", dir}})
		if err != nil {
			return fmt.Errorf("encoding the Cursor hook rule: %w", err)
		}
		kept = append(kept, raw)
		hooks["enabled"] = json.RawMessage(`true`)
	}
	hooks["events"], err = json.Marshal(kept)
	if err != nil {
		return fmt.Errorf("encoding CodexBar hook rules: %w", err)
	}
	config["hooks"], err = json.Marshal(hooks)
	if err != nil {
		return fmt.Errorf("encoding CodexBar hooks: %w", err)
	}
	updated, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the CodexBar configuration: %w", err)
	}
	return writePrivate(path, append(updated, '\n'), func() error {
		current, err := readRegular(path, maxAppConfig)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !bytes.Equal(current, original) {
			return errors.New("CodexBar configuration changed during setup; retry")
		}
		return nil
	})
}

func readRegular(path string, maxSize int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("checking the local file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil, errors.New("expected a small, regular local configuration file")
	}
	f, err := os.Open(path) //nolint:gosec // the configured path was checked above
	if err != nil {
		return nil, fmt.Errorf("opening the local file: %w", err)
	}
	defer f.Close()
	return limitedRead(f, maxSize)
}

func limitedRead(reader io.Reader, maxSize int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading Cursor data: %w", err)
	}
	if int64(len(data)) > maxSize {
		return nil, errors.New("input exceeds the Cursor data size limit")
	}
	return data, nil
}

type appUsage struct {
	Event                  string     `json:"event"`
	Provider               string     `json:"provider"`
	Account                string     `json:"account"`
	Timestamp              time.Time  `json:"timestamp"`
	UsagePercent           *float64   `json:"usagePercent,omitempty"`
	WindowMinutes          int        `json:"windowMinutes,omitempty"`
	ResetAt                *time.Time `json:"resetAt,omitempty"`
	SecondaryUsagePercent  *float64   `json:"secondaryUsagePercent,omitempty"`
	SecondaryWindowMinutes int        `json:"secondaryWindowMinutes,omitempty"`
	SecondaryResetAt       *time.Time `json:"secondaryResetAt,omitempty"`
}

func (value appUsage) reading(now time.Time) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	if value.Event != appEventUpdated || value.Provider != ID || value.Timestamp.After(now.Add(time.Minute)) ||
		now.Sub(value.Timestamp) > appEventMaxAge {
		return agentlink.DiscoveredAccount{}, nil, errors.New("expected a current CodexBar Cursor usage_updated event")
	}
	toWindow := func(fraction *float64, minutes int, reset *time.Time) *window {
		if fraction == nil || *fraction < 0 || *fraction > 1 {
			return nil
		}
		percent := *fraction * 100
		return &window{UsedPercent: &percent, WindowMinutes: minutes, ResetsAt: reset}
	}
	account, reports, err := cursorUsage(value.Account, value.Timestamp,
		toWindow(value.UsagePercent, value.WindowMinutes, value.ResetAt),
		toWindow(value.SecondaryUsagePercent, value.SecondaryWindowMinutes, value.SecondaryResetAt), nil)
	if err != nil || len(reports) == 0 {
		return agentlink.DiscoveredAccount{}, nil, errors.New("expected a valid account email and at least one quota window in the Cursor App event")
	}
	return account, reports, nil
}

// AcceptAppUsage stores only the supported quota fields from the explicitly enabled local callback.
func AcceptAppUsage(dir string, input io.Reader, now time.Time) error {
	enabled, err := HasAppHook(dir)
	if err != nil || !enabled {
		return errors.New("this Agent profile has no active Cursor App callback")
	}
	data, err := limitedRead(input, maxHookEvent)
	if err != nil {
		return err
	}
	var value appUsage
	if json.Unmarshal(data, &value) != nil {
		return errors.New("invalid CodexBar Cursor event")
	}
	account, _, err := value.reading(now)
	if err != nil {
		return err
	}
	grants, err := sharing.Load(dir)
	if err != nil || !grants.Allows(account.Ref, value.Timestamp) {
		return errors.New("the Cursor App event is outside local reporting consent")
	}
	value.Account = account.Ref.ExternalID
	path := filepath.Join(dir, appUsageFile)
	previous, err := readRegular(path, maxHookEvent)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var prior appUsage
	if json.Unmarshal(previous, &prior) == nil && !value.Timestamp.After(prior.Timestamp) {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encoding the local Cursor reading: %w", err)
	}
	return writePrivate(path, encoded, func() error {
		current, err := readRegular(path, maxHookEvent)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !bytes.Equal(current, previous) {
			return errors.New("another Cursor App event was stored concurrently")
		}
		return nil
	})
}

func loadAppUsage(dir string, now time.Time) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	data, err := readRegular(filepath.Join(dir, appUsageFile), maxHookEvent)
	if errors.Is(err, os.ErrNotExist) {
		return agentlink.DiscoveredAccount{}, nil, nil
	}
	if err != nil {
		return agentlink.DiscoveredAccount{}, nil, err
	}
	var value appUsage
	if json.Unmarshal(data, &value) != nil {
		return agentlink.DiscoveredAccount{}, nil, errors.New("invalid local Cursor App reading")
	}
	if now.Sub(value.Timestamp) > appEventMaxAge {
		return agentlink.DiscoveredAccount{}, nil, nil
	}
	return value.reading(now)
}

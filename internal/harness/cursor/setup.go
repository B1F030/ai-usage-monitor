// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const settingsFile = "cursor-reporting.json"

type settings struct {
	CLI        string `json:"cli,omitempty"`
	HookConfig string `json:"hook_config,omitempty"`
}

func loadSettings(dir string) (settings, error) {
	var value settings
	b, err := os.ReadFile(filepath.Join(dir, settingsFile)) //nolint:gosec // private Agent profile
	if errors.Is(err, os.ErrNotExist) {
		return value, nil
	}
	if err != nil {
		return value, fmt.Errorf("reading Cursor setup: %w", err)
	}
	if json.Unmarshal(b, &value) != nil || (value.CLI != "" && !filepath.IsAbs(value.CLI)) ||
		(value.HookConfig != "" && (!filepath.IsAbs(value.HookConfig) || value.CLI != "")) {
		return settings{}, errors.New("invalid Cursor setup")
	}
	return value, nil
}

// ReportingCLI returns the checked executable on configured devices and keeps discovery on older ones.
func ReportingCLI(ctx context.Context, dir string) (string, error) {
	value, err := loadSettings(dir)
	if err != nil {
		return "", err
	}
	if value.CLI != "" {
		return value.CLI, nil
	}
	return findCLI(ctx, dir)
}

// SetupCLI reuses a pinned executable if it is still runnable and can recover a removed installation.
func SetupCLI(ctx context.Context, dir string, progress io.Writer) (string, error) {
	value, err := loadSettings(dir)
	if err != nil {
		return "", err
	}
	binary := value.CLI
	if binary == "" || !runnableCLI(ctx, binary) {
		if err := PrepareCLI(ctx, dir, progress); err != nil {
			return "", err
		}
		binary, err = findCLI(ctx, dir)
		if err != nil {
			return "", err
		}
	}
	resolved, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return "", fmt.Errorf("resolving the CodexBar CLI path: %w", err)
	}
	return resolved, nil
}

// UseCLI preserves the executable whose real usage check passed.
func UseCLI(dir, binary string) error {
	if !filepath.IsAbs(binary) {
		return errors.New("CodexBar CLI path must be absolute")
	}
	if err := RemoveAppHook(dir); err != nil {
		return err
	}
	return saveSettings(dir, settings{CLI: binary})
}

func HasAppHook(dir string) (bool, error) {
	value, err := loadSettings(dir)
	return value.HookConfig != "", err
}

func saveSettings(dir string, value settings) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encoding Cursor reporting settings: %w", err)
	}
	return writePrivate(filepath.Join(dir, settingsFile), data, nil)
}

func writePrivate(path string, data []byte, beforeReplace func() error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".aum-cursor-")
	if err != nil {
		return fmt.Errorf("creating a private temporary file: %w", err)
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if beforeReplace != nil {
		if err := beforeReplace(); err != nil {
			return err
		}
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("saving the local file: %w", err)
	}
	return nil
}

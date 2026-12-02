// SPDX-License-Identifier: SUL-1.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
)

const antigravityCommand = "antigravity-statusline"

func antigravityStatusline(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return captureAntigravity(stdout, stderr)
	}
	if len(args) != 1 || (args[0] != "install" && args[0] != "uninstall") {
		fmt.Fprintln(stderr, "usage: ai-monitor-agent antigravity-statusline install|uninstall")
		return 2
	}
	home, err := agent.HomeDir()
	if err == nil {
		err = configureAntigravity(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), args[0] == "uninstall")
	}
	if err != nil {
		fmt.Fprintln(stderr, "Antigravity status line:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Antigravity status line updated.")
	return 0
}

func configureAntigravity(path string, uninstall bool) error {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return err
	}
	return editAntigravityStatusline(path, uninstall, executable, nil)
}

func editAntigravityStatusline(path string, uninstall bool, executable string, owns func(string) bool) error {
	raw, err := os.ReadFile(path)
	if uninstall && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	settings := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
			return errors.New("settings must be a JSON object")
		}
	}
	field := settings["statusLine"]
	var existing struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(field, &existing)
	command, err := statuslineCommand(executable, runtime.GOOS)
	if err != nil {
		return err
	}
	owned := existing.Command == command
	if uninstall {
		if owns != nil {
			program, ok := strings.CutSuffix(existing.Command, " "+antigravityCommand)
			program = strings.TrimPrefix(program, "call ")
			program = strings.ReplaceAll(strings.Trim(program, `"'`), `'\''`, "'")
			expected, err := statuslineCommand(program, runtime.GOOS)
			owned = ok && err == nil && expected == existing.Command && owns(program)
		}
		if !owned {
			return nil
		}
		delete(settings, "statusLine")
	} else {
		if owned {
			return nil
		}
		if len(field) != 0 && string(field) != "null" {
			return errors.New("a custom status line already exists; keep it or configure the capture command in settings.json")
		}
		settings["statusLine"], err = json.Marshal(map[string]any{
			"type": "command", "command": command, "stack_with_default": true,
		})
		if err != nil {
			return err
		}
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return writeSetupFile(path, append(out, '\n'), 0600)
}

func statuslineCommand(exe, goos string) (string, error) {
	if strings.ContainsAny(exe, "\x00\r\n") {
		return "", errors.New("unsupported characters in executable path")
	}
	if goos == "windows" {
		// Antigravity launches status lines with cmd.exe on Windows.
		if strings.ContainsAny(exe, "\"%!") {
			return "", errors.New("unsupported characters in Windows executable path")
		}
		return "call \"" + exe + "\" " + antigravityCommand, nil
	}
	return "'" + strings.ReplaceAll(exe, "'", "'\\''") + "' " + antigravityCommand, nil
}

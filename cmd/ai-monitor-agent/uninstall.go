// SPDX-License-Identifier: SUL-1.0

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/harness/claudecode"
)

var profileName = regexp.MustCompile(`^[a-f0-9]{64}$`)

type installations struct {
	executables map[string]string
	dataDirs    []string
	docDirs     []string
	parents     []string
	profiles    []string
	customData  string
}

func uninstallCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: ai-monitor-agent uninstall")
		return 2
	}
	if err := uninstallAgent(); err != nil {
		fmt.Fprintln(stderr, "Uninstall incomplete:", err)
		return 1
	}
	fmt.Fprintln(stdout, "AI Monitor removed for this user.")
	return 0
}

func uninstallAgent() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	paths, err := findInstallations(home, config, os.Getenv("LOCALAPPDATA"), os.Getenv("AICM_AGENT_DATA"))
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		for installed := range paths.executables {
			if strings.EqualFold(exe, installed) {
				return errors.New("use the uninstall command from the platform to remove a running Windows executable")
			}
		}
	}
	clientHome, err := agent.HomeDir()
	if err != nil {
		return err
	}
	if err := stopAgentStartup(paths); err != nil {
		return fmt.Errorf("removing agent startup: %w", err)
	}
	if err := stopAgentProcesses(paths.executables); err != nil {
		return fmt.Errorf("stopping agent processes: %w", err)
	}
	if err := restoreStatuslines(paths, home, clientHome); err != nil {
		return fmt.Errorf("restoring tool settings: %w", err)
	}
	return removeInstallations(paths)
}

func findInstallations(home, config, local, custom string) (installations, error) {
	paths := installations{executables: map[string]string{}}
	names := []string{"ai-monitor-agent", "aicm-agent"}
	for _, name := range names {
		root := filepath.Join(home, ".local", "share", name)
		bin := filepath.Join(home, ".local", "bin", name)
		docs := root
		managedName := name
		if runtime.GOOS == "windows" {
			if !filepath.IsAbs(local) {
				return paths, errors.New("LOCALAPPDATA must be set to an absolute directory")
			}
			root = filepath.Join(local, "AI Monitor")
			managedName += ".exe"
			bin = filepath.Join(root, "bin", managedName)
			docs = filepath.Join(root, "licenses")
			paths.parents = append(paths.parents, filepath.Join(root, "bin"), root)
		}
		data := filepath.Join(config, name)
		paths.executables[bin] = data
		paths.dataDirs = append(paths.dataDirs, data)
		paths.docDirs = append(paths.docDirs, docs)
		profiles := filepath.Join(root, "reporting")
		if !slices.Contains(paths.profiles, profiles) {
			paths.profiles = append(paths.profiles, profiles)
		}
		if err := checkOwnedPath(profiles); err != nil {
			return paths, err
		}
		entries, err := os.ReadDir(profiles)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return paths, err
		}
		for _, entry := range entries {
			if !profileName.MatchString(entry.Name()) {
				continue
			}
			dir := filepath.Join(profiles, entry.Name())
			if !entry.IsDir() {
				return paths, fmt.Errorf("reporting path is not an owned directory: %s", dir)
			}
			paths.dataDirs = append(paths.dataDirs, dir)
			paths.executables[filepath.Join(dir, managedName)] = dir
			updates := filepath.Join(dir, updateDirectory)
			if err := checkOwnedPath(updates); err != nil {
				return paths, err
			}
			versions, err := os.ReadDir(updates)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return paths, fmt.Errorf("listing Agent updates: %w", err)
			}
			for _, build := range versions {
				_, err := strconv.ParseUint(build.Name(), 10, 64)
				if build.IsDir() && (err == nil || strings.HasPrefix(build.Name(), ".stage-")) {
					paths.executables[filepath.Join(updates, build.Name(), managedName)] = dir
				}
			}
		}
		paths.parents = append([]string{profiles}, paths.parents...)
	}
	if custom != "" {
		if err := checkOwnedPath(custom); err != nil {
			return paths, err
		}
		if _, err := agent.Load(custom); err == nil {
			paths.customData = custom
		} else if !errors.Is(err, os.ErrNotExist) {
			return paths, errors.New("AICM_AGENT_DATA is not a recognizable agent data directory")
		}
	}
	for name := range paths.executables {
		if err := checkOwnedPath(filepath.Dir(name)); err != nil {
			return paths, err
		}
	}
	for _, path := range append(slices.Clone(paths.dataDirs), paths.docDirs...) {
		if err := checkOwnedPath(path); err != nil {
			return paths, err
		}
	}
	return paths, nil
}

func checkOwnedPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("expected an absolute installation path: %s", path)
	}
	for parent := filepath.Clean(path); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		info, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("refusing to follow a non-directory or linked installation path: %s", parent)
		}
	}
	return nil
}

func (paths installations) dataForExecutable(executable string) (string, bool) {
	if !filepath.IsAbs(executable) {
		return "", false
	}
	executable = filepath.Clean(executable)
	for path, data := range paths.executables {
		if path == executable || runtime.GOOS == "windows" && strings.EqualFold(path, executable) {
			return data, true
		}
	}
	for _, root := range paths.profiles {
		dir := filepath.Dir(executable)
		rel, err := filepath.Rel(root, dir)
		if err != nil || !profileName.MatchString(rel) {
			continue
		}
		name := filepath.Base(executable)
		if runtime.GOOS == "windows" {
			name = strings.TrimSuffix(strings.ToLower(name), ".exe")
		}
		if name == "ai-monitor-agent" || name == "aicm-agent" {
			return dir, true
		}
	}
	return "", false
}

func restoreStatuslines(paths installations, homes ...string) error {
	fallbacks := slices.Clone(paths.dataDirs)
	if paths.customData != "" {
		fallbacks = append([]string{paths.customData}, fallbacks...)
	}
	for index, home := range homes {
		if index > 0 && home == homes[0] {
			continue
		}
		if err := claudecode.RestoreAgentStatuslines(home, paths.dataForExecutable, fallbacks); err != nil {
			return err
		}
		if err := editAntigravityStatusline(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), true, "", func(path string) bool {
			_, owned := paths.dataForExecutable(path)
			return owned
		}); err != nil {
			return err
		}
	}
	return nil
}

func removeInstallations(paths installations) error {
	var errs []error
	for path := range paths.executables {
		if err := removeServiceFile(path); err != nil {
			errs = append(errs, err)
		}
	}
	for _, dir := range paths.dataDirs {
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
		}
	}
	if paths.customData != "" {
		// An operator-supplied directory can contain unrelated files.
		var customErrors []error
		for _, name := range []string{
			"machine.token", "machine-id", "cursors.json", "runner.lock", "spool", "sharing",
			"claude-statuslines", "statusline.json", "claude-statusline.jsonl", "claude-sessions",
			"antigravity-snapshots", "antigravity-statusline.jsonl", "agent.log",
		} {
			if err := os.RemoveAll(filepath.Join(paths.customData, name)); err != nil {
				customErrors = append(customErrors, err)
			}
		}
		if len(customErrors) == 0 {
			if err := removeServiceFile(filepath.Join(paths.customData, "config.json")); err != nil {
				customErrors = append(customErrors, err)
			}
		}
		errs = append(errs, customErrors...)
	}
	for _, dir := range paths.docDirs {
		for _, name := range []string{"LICENSE", "TRADEMARKS.md", "THIRD_PARTY_NOTICES.md"} {
			if err := removeServiceFile(filepath.Join(dir, name)); err != nil {
				errs = append(errs, err)
			}
		}
		paths.parents = append([]string{dir}, paths.parents...)
	}
	for _, dir := range paths.parents {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
			if err := removeServiceFile(dir); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// SPDX-License-Identifier: SUL-1.0

package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

const userService = "io.github.b1f030.ai-monitor-agent"

func serviceCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || (args[0] != "install" && args[0] != "uninstall") {
		fmt.Fprintln(stderr, "usage:", version.AgentBinary, "service install|uninstall")
		return 2
	}
	if err := manageService(args[0]); err != nil {
		fmt.Fprintln(stderr, "service:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Agent service updated.")
	return 0
}

type serviceSetting struct{ name, value string }

func manageService(action string) error {
	uninstall := action == "uninstall"
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	profile := serviceProfile(exe)
	var dataDir string
	var settings []serviceSetting
	if !uninstall {
		a, dir, err := newAgent(io.Discard)
		if err != nil {
			return err
		}
		if !a.Enrolled() {
			return errors.New("enroll this device first")
		}
		dataDir, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
		clientHome, err := agent.HomeDir()
		if err != nil {
			return err
		}
		settings = append(settings, serviceSetting{"AICM_AGENT_DATA", dataDir}, serviceSetting{"AICM_AGENT_HOME", clientHome})
		for _, key := range []string{"PATH", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CODEXBAR_CONFIG", "XDG_CONFIG_HOME"} {
			if value := os.Getenv(key); value != "" {
				settings = append(settings, serviceSetting{key, value})
			}
		}
		if strings.ContainsAny(exe, "\x00\r\n") {
			return errors.New("unsupported characters in executable path")
		}
		for _, setting := range settings {
			if strings.ContainsAny(setting.value, "\x00\r\n") {
				return fmt.Errorf("unsupported characters in %s", setting.name)
			}
		}
	}

	return updateService(action, profile, exe, home, dataDir, settings)
}

func serviceProfile(exe string) string {
	dir := filepath.Dir(exe)
	if profile := filepath.Base(dir); filepath.Base(filepath.Dir(dir)) == "reporting" && profileName.MatchString(profile) {
		return "-" + profile
	}
	return ""
}

func updateService(action, profile, exe, home, dataDir string, settings []serviceSetting) error {
	uninstall := action == "uninstall"
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		label := userService + profile
		path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
		domain := "gui/" + strconv.Itoa(os.Getuid())
		target := domain + "/" + label
		if runServiceControl(ctx, "/bin/launchctl", "print", target) == nil {
			if err := runServiceControl(ctx, "/bin/launchctl", "bootout", target); err != nil {
				return err
			}
		}
		if uninstall {
			return removeServiceFile(path)
		}
		if profile != "" {
			if err := stopAgentProcesses(map[string]string{exe: dataDir}); err != nil {
				return err
			}
		}
		if err := writeSetupFile(path, []byte(launchAgent(label, exe, dataDir, settings)), 0600); err != nil {
			return err
		}
		return runServiceControl(ctx, "/bin/launchctl", "bootstrap", domain, path)
	case "linux":
		config, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		name := "ai-monitor-agent" + profile + ".service"
		path := filepath.Join(config, "systemd", "user", name)
		if uninstall {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
			if err := runServiceControl(ctx, "systemctl", "--user", "disable", "--now", name); err != nil {
				return err
			}
			if err := removeServiceFile(path); err != nil {
				return err
			}
			return runServiceControl(ctx, "systemctl", "--user", "daemon-reload")
		}
		if profile != "" {
			if runServiceControl(ctx, "systemctl", "--user", "is-active", "--quiet", name) == nil {
				if err := runServiceControl(ctx, "systemctl", "--user", "stop", name); err != nil {
					return err
				}
			}
			if err := stopAgentProcesses(map[string]string{exe: dataDir}); err != nil {
				return err
			}
		}
		if err := writeSetupFile(path, []byte(systemdUnit(exe, settings)), 0600); err != nil {
			return err
		}
		if err := runServiceControl(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		if err := runServiceControl(ctx, "systemctl", "--user", "enable", name); err != nil {
			return err
		}
		return runServiceControl(ctx, "systemctl", "--user", "restart", name)
	case "windows":
		return updateWindowsService(ctx, action, "AI Monitor"+profile, exe)
	default:
		return errors.New("automatic background reporting is unavailable on this system")
	}
}

func updateWindowsService(ctx context.Context, action, name, exe string) error {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `
$ErrorActionPreference = 'Stop'
$name = $env:AICM_SERVICE_NAME
$exe = $env:AICM_SERVICE_EXE
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
# Include the user's SID in the task name so local Windows users cannot collide.
$name = "$name-$sid"
$task = Get-ScheduledTask -TaskPath '\' -TaskName $name -ErrorAction SilentlyContinue
if ($task) {
  if (@($task.Actions).Count -ne 1 -or $task.Actions[0].Execute -ne $exe) {
    throw "A task with this name already runs a different program."
  }
  if ($task.State -eq 'Running') { $task | Stop-ScheduledTask }
  if ($env:AICM_SERVICE_ACTION -eq 'uninstall') {
    $task | Unregister-ScheduledTask -Confirm:$false
    return
  }
}
if ($env:AICM_SERVICE_ACTION -eq 'uninstall') { return }
$action = New-ScheduledTaskAction -Execute $exe -Argument $env:AICM_SERVICE_RUNNER
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $sid
$principal = New-ScheduledTaskPrincipal -UserId $sid -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskPath '\' -TaskName $name -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskPath '\' -TaskName $name
`)
	cmd.Env = append(os.Environ(), "AICM_SERVICE_ACTION="+action, "AICM_SERVICE_NAME="+name,
		"AICM_SERVICE_EXE="+exe, "AICM_SERVICE_RUNNER="+serviceRunner(exe))
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("updating the current user's scheduled task: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func runServiceControl(ctx context.Context, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", filepath.Base(program), strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func removeServiceFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func launchAgent(label, exe, dataDir string, settings []serviceSetting) string {
	var body strings.Builder
	element := func(tag, value string) {
		fmt.Fprintf(&body, "<%s>", tag)
		_ = xml.EscapeText(&body, []byte(value))
		fmt.Fprintf(&body, "</%s>\n", tag)
	}
	body.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\"><dict>\n")
	element("key", "Label")
	element("string", label)
	element("key", "ProgramArguments")
	body.WriteString("<array>\n")
	element("string", exe)
	element("string", serviceRunner(exe))
	body.WriteString("</array>\n<key>RunAtLoad</key><true/>\n<key>KeepAlive</key><true/>\n<key>ThrottleInterval</key><integer>15</integer>\n")
	element("key", "EnvironmentVariables")
	body.WriteString("<dict>\n")
	for _, setting := range settings {
		element("key", setting.name)
		element("string", setting.value)
	}
	body.WriteString("</dict>\n")
	element("key", "StandardErrorPath")
	element("string", filepath.Join(dataDir, "agent.log"))
	body.WriteString("</dict></plist>\n")
	return body.String()
}

func systemdUnit(exe string, settings []serviceSetting) string {
	quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
	var body strings.Builder
	body.WriteString("[Unit]\nDescription=" + version.ProductName + " device agent\n\n[Service]\n")
	fmt.Fprintf(&body, "ExecStart=%s %s\n", quote(":"+exe), serviceRunner(exe))
	for _, setting := range settings {
		fmt.Fprintf(&body, "Environment=%s\n", quote(setting.name+"="+setting.value))
	}
	body.WriteString("Restart=always\nRestartSec=15s\n\n[Install]\nWantedBy=default.target\n")
	return body.String()
}

func writeSetupFile(path string, body []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+version.Name+"-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("syncing setup file: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("replacing setup file: %w", err)
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

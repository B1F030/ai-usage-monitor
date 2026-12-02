// SPDX-License-Identifier: SUL-1.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func windowsCleanup(known map[string]string, script string, bin string) error {
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	payload, err := json.Marshal(names)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`$ErrorActionPreference = 'Stop'
$names = ConvertFrom-Json $env:AICM_REMOVE_EXECUTABLES
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
function Test-OwnedPath([string]$path) {
  if (!$path) { return $false }
  return $names -contains [Environment]::ExpandEnvironmentVariables($path.Trim('"'))
}
`+script)
	cmd.Env = append(os.Environ(), "AICM_REMOVE_EXECUTABLES="+string(payload), "AICM_REMOVE_BIN="+bin)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func stopAgentStartup(paths installations) error {
	// Match the per-user task's executable, never the task display name alone.
	bin := filepath.Join(os.Getenv("LOCALAPPDATA"), "AI Monitor", "bin")
	return windowsCleanup(paths.executables, `
Get-ScheduledTask | ForEach-Object {
  $task = $_
  $ownedActions = @($task.Actions | Where-Object { Test-OwnedPath $_.Execute })
  if ($ownedActions.Count -gt 0 -and $ownedActions.Count -eq @($task.Actions).Count -and $task.Principal.UserId) {
    $user = $task.Principal.UserId
    if ($user -notmatch '^S-1-') {
      try { $user = [Security.Principal.NTAccount]::new($user).Translate([Security.Principal.SecurityIdentifier]).Value }
      catch { $user = '' }
    }
    if ($user -eq $sid) {
      if ($task.State -eq 'Running') { $task | Stop-ScheduledTask }
      $task | Unregister-ScheduledTask -Confirm:$false
    }
  }
}
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath) {
  $entries = @($userPath -split ';' | Where-Object {
    [Environment]::ExpandEnvironmentVariables($_.Trim().Trim('"')).TrimEnd('\') -ne $env:AICM_REMOVE_BIN
  })
  $updated = $entries -join ';'
  if ($updated -ne $userPath) { [Environment]::SetEnvironmentVariable('Path', $updated, 'User') }
}
`, bin)
}

func stopAgentProcesses(known map[string]string) error {
	return windowsCleanup(known, `
Get-CimInstance Win32_Process -Filter "Name = 'ai-monitor-agent.exe' OR Name = 'aicm-agent.exe'" | ForEach-Object {
  if (Test-OwnedPath $_.ExecutablePath) {
    $owner = Invoke-CimMethod -InputObject $_ -MethodName GetOwnerSid
    if ($owner.ReturnValue -eq 0 -and $owner.Sid -eq $sid) {
      $agentProcess = Get-Process -Id $_.ProcessId -ErrorAction SilentlyContinue
      if ($agentProcess -and (Test-OwnedPath $agentProcess.Path)) {
        $agentProcess | Stop-Process
        if (!$agentProcess.WaitForExit(8000)) { throw 'Agent process is still running.' }
      }
    }
  }
}
`, "")
}

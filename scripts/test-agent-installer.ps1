# SPDX-License-Identifier: SUL-1.0
param([Parameter(Mandatory = $true)][string]$Assets)

$ErrorActionPreference = 'Stop'
$env:AI_MONITOR_INSTALL_TEST_ASSETS = (Resolve-Path -LiteralPath $Assets).Path
$env:AI_MONITOR_INSTALL_TEST_TAMPER = 'no'

function gh {
    if ($env:AI_MONITOR_INSTALL_TEST_MODE -eq 'hub') { throw 'Hub install invoked GitHub CLI.' }
    $global:LASTEXITCODE = 0
    if ($args[0] -ne 'release') { throw 'Unexpected CLI command.' }
    if ($args[1] -eq 'view') { return 'agent-v0.1.0' }
    if ($args[1] -ne 'download' -or $args[2] -ne 'agent-v0.1.0') {
        throw 'Expected a download pinned to the release tag.'
    }
    if ($args[-2] -ne '--dir') { throw 'Expected a download directory.' }
    $destination = $args[-1]
    $patterns = foreach ($i in 3..($args.Count - 2)) {
        if ($args[$i] -eq '--pattern') { $args[$i + 1] }
    }
    if ($patterns.Count -ne 2) { throw 'Expected one archive and its checksum manifest.' }
    foreach ($pattern in $patterns) {
        $file = Join-Path $env:AI_MONITOR_INSTALL_TEST_ASSETS $pattern
        Copy-Item -LiteralPath $file -Destination $destination
        if ($env:AI_MONITOR_INSTALL_TEST_TAMPER -eq 'yes' -and $pattern -like '*.zip') {
            Add-Content -LiteralPath (Join-Path $destination $pattern) -Value 'invalid'
        }
    }
}

function Invoke-WebRequest {
    param([switch]$UseBasicParsing, [int]$MaximumRedirection, [Uri]$Uri, [hashtable]$Headers, [string]$OutFile)
    if (-not $UseBasicParsing -or $MaximumRedirection -ne 0 -or
        $Uri.Host -ne 'hub.example.invalid' -or $Uri.Scheme -ne 'https' -or $Uri.Query -or
        $Headers.Authorization -ne 'Bearer aicm_et_sample-token' -or
        $Headers['X-AI-Monitor-Org'] -ne '00000000-0000-0000-0000-000000000001' -or
        $Uri.AbsolutePath -notmatch '^/api/agent/release/(ai-monitor-agent-windows-(amd64|arm64)\.zip|SHA256SUMS)$') {
        throw 'Unexpected Hub download request.'
    }
    Copy-Item -LiteralPath (Join-Path $env:AI_MONITOR_INSTALL_TEST_ASSETS $Matches[1]) -Destination $OutFile
}

$originalLocal = $env:LOCALAPPDATA
$originalHome = $env:USERPROFILE
$originalAppData = $env:APPDATA
$originalPath = $env:Path
$originalAgentData = $env:AICM_AGENT_DATA
$originalAgentHome = $env:AICM_AGENT_HOME
$originalClaudeConfig = $env:CLAUDE_CONFIG_DIR
$originalUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$env:LOCALAPPDATA = Join-Path ([IO.Path]::GetTempPath()) ('ai-usage-monitor-installer-' + [Guid]::NewGuid().ToString('N'))
$env:USERPROFILE = Join-Path $env:LOCALAPPDATA 'profile'
$env:APPDATA = Join-Path $env:LOCALAPPDATA 'roaming'
$env:AICM_AGENT_DATA = Join-Path $env:LOCALAPPDATA 'agent-data'
$env:AICM_AGENT_HOME = $env:USERPROFILE
$env:CLAUDE_CONFIG_DIR = Join-Path $env:USERPROFILE '.claude'
try {
    & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1"
    $exe = Join-Path $env:LOCALAPPDATA 'AI Usage Monitor\bin\aum-agent.exe'
    if (-not (Test-Path -LiteralPath $exe)) { throw 'Agent was not installed.' }
    $hash = (Get-FileHash $exe).Hash
    $env:AI_MONITOR_INSTALL_TEST_TAMPER = 'yes'
    $rejected = $false
    try {
        & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1"
    } catch {
        if ($_.Exception.Message -notlike '*SHA-256 verification failed*') { throw }
        $rejected = $true
    }
    if (-not $rejected -or $hash -ne (Get-FileHash $exe).Hash) {
        throw 'A damaged archive was accepted.'
    }

    $env:AI_MONITOR_INSTALL_TEST_MODE = 'hub'
    Remove-Item -LiteralPath $exe
    $pairingRejected = $false
    try {
        & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1" -HubUrl 'https://hub.example.invalid' -Organization '00000000-0000-0000-0000-000000000001' -HubKey 'invalid-key' -EnrollToken 'aicm_et_sample-token'
    } catch {
        if ($_.Exception.Message -notlike '*Agent was installed, but Hub pairing failed*') { throw }
        $pairingRejected = $true
    }
    if (-not $pairingRejected -or (Get-FileHash $exe).Hash -ne $hash) {
        throw 'Expected the Hub archive to be installed and its invalid pairing to be rejected.'
    }
    Remove-Item Env:AI_MONITOR_INSTALL_TEST_MODE
    $oldBin = Join-Path $env:LOCALAPPDATA 'AI Monitor\bin'
    New-Item -ItemType Directory -Path $oldBin -Force | Out-Null
    $legacy = Join-Path $oldBin 'aicm-agent.exe'
    $previous = Join-Path $oldBin 'ai-monitor-agent.exe'
    $unrelated = Join-Path $env:LOCALAPPDATA 'keep.txt'
    Set-Content -LiteralPath $legacy -Value 'legacy'
    Set-Content -LiteralPath $previous -Value 'previous'
    Set-Content -LiteralPath $unrelated -Value 'keep'
    $rejected = $false
    try {
        & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1" -Uninstall
    } catch {
        if ($_.Exception.Message -notlike '*SHA-256 verification failed*') { throw }
        $rejected = $true
    }
    if (-not $rejected -or $hash -ne (Get-FileHash $exe).Hash) {
        throw 'A damaged uninstall archive was accepted.'
    }
    $env:AI_MONITOR_INSTALL_TEST_TAMPER = 'no'
    & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1" -Uninstall
    & "$PSScriptRoot/../internal/agentinstall/install-agent.ps1" -Uninstall
    if ((Test-Path -LiteralPath $exe) -or (Test-Path -LiteralPath $previous) -or
        (Test-Path -LiteralPath $legacy) -or !(Test-Path -LiteralPath $unrelated)) {
        throw 'Uninstall did not remove exactly the managed Agent files.'
    }
    # GitHub's PowerShell wrapper otherwise propagates the expected native failure.
    $global:LASTEXITCODE = 0
} catch {
    [Console]::Error.WriteLine($_.ScriptStackTrace)
    throw
} finally {
    [Environment]::SetEnvironmentVariable('Path', $originalUserPath, 'User')
    $env:Path = $originalPath
    $env:AICM_AGENT_DATA = $originalAgentData
    $env:AICM_AGENT_HOME = $originalAgentHome
    $env:CLAUDE_CONFIG_DIR = $originalClaudeConfig
    $env:USERPROFILE = $originalHome
    $env:APPDATA = $originalAppData
    if (Test-Path -LiteralPath $env:LOCALAPPDATA) {
        Remove-Item -LiteralPath $env:LOCALAPPDATA -Recurse -Force
    }
    $env:LOCALAPPDATA = $originalLocal
    Remove-Item Env:AI_MONITOR_INSTALL_TEST_ASSETS, Env:AI_MONITOR_INSTALL_TEST_TAMPER, Env:AI_MONITOR_INSTALL_TEST_MODE -ErrorAction SilentlyContinue
}

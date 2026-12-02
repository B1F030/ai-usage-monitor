# SPDX-License-Identifier: SUL-1.0
param([string]$HubUrl, [string]$Organization, [string]$HubKey, [string]$EnrollToken, [switch]$Uninstall)

$ErrorActionPreference = 'Stop'
if ($Uninstall -and ($HubUrl -or $Organization -or $HubKey -or $EnrollToken)) {
    throw 'Uninstall does not use Hub enrollment credentials.'
}
if ($HubUrl) {
    $uri = [Uri]$HubUrl
    if (($uri.Scheme -ne 'https' -and -not ($uri.Scheme -eq 'http' -and $uri.IsLoopback)) -or
        $uri.UserInfo -or $uri.Query -or $uri.Fragment -or
        $Organization -notmatch '^[A-Fa-f0-9-]+$' -or $EnrollToken -notmatch '^[A-Za-z0-9_-]+$' -or -not $HubKey) {
        throw 'A valid Hub URL and enrollment credential are required.'
    }
    $headers = @{ Authorization = "Bearer $EnrollToken"; 'X-AI-Monitor-Org' = $Organization }
}

$repo = $env:AICM_AGENT_RELEASE_REPO
if (-not $repo) { $repo = 'B1F030/ai-usage-monitor' }
if (-not $HubUrl -and -not (Get-Command gh -ErrorAction SilentlyContinue)) {
    throw 'Install GitHub CLI (gh), sign in with gh auth login, and retry.'
}
$architecture = $env:PROCESSOR_ARCHITEW6432
if (-not $architecture) { $architecture = $env:PROCESSOR_ARCHITECTURE }
switch ($architecture) {
    'ARM64' { $arch = 'arm64' }
    'AMD64' { $arch = 'amd64' }
    default { throw 'Unsupported CPU. Use Windows ARM64 or x86-64.' }
}
$archive = "ai-monitor-agent-windows-$arch.zip"
if (-not $HubUrl) {
    $tag = gh release view --repo $repo --json tagName --jq .tagName
    if ($LASTEXITCODE -ne 0 -or $tag -notmatch '^agent-v[0-9]') {
        throw 'No trusted Agent release tag was returned.'
    }
}

$work = Join-Path ([IO.Path]::GetTempPath()) ('ai-usage-monitor-agent-' + [Guid]::NewGuid().ToString('N'))
$installDir = Join-Path $env:LOCALAPPDATA 'AI Usage Monitor\bin'
$exe = Join-Path $installDir 'aum-agent.exe'
New-Item $work -ItemType Directory | Out-Null
try {
    if ($HubUrl) {
        foreach ($asset in @($archive, 'SHA256SUMS')) {
            Invoke-WebRequest -UseBasicParsing -MaximumRedirection 0 -Uri "$HubUrl/api/agent/release/$asset" -Headers $headers -OutFile (Join-Path $work $asset)
        }
    } else {
        gh release download $tag --repo $repo --pattern $archive --pattern SHA256SUMS --dir $work
        if ($LASTEXITCODE -ne 0) { throw 'Could not download the Agent release.' }
    }
    $zip = Join-Path $work $archive
    $expected = @(Get-Content (Join-Path $work 'SHA256SUMS') | ForEach-Object {
        $fields = $_ -split '\s+'
        if ($fields.Count -eq 2 -and $fields[1] -ceq $archive) { $fields[0] }
    })
    if ($expected.Count -ne 1 -or $expected[0] -ine (Get-FileHash -Algorithm SHA256 $zip).Hash) {
        throw 'Agent archive SHA-256 verification failed.'
    }
    $unpacked = Join-Path $work 'unpacked'
    Expand-Archive -LiteralPath $zip -DestinationPath $unpacked
    if ($Uninstall) {
        & (Join-Path $unpacked 'ai-monitor-agent.exe') uninstall
        if ($LASTEXITCODE -ne 0) { throw 'Agent uninstall did not complete.' }
        return
    }
    New-Item $installDir -ItemType Directory -Force | Out-Null
    $docs = Join-Path $env:LOCALAPPDATA 'AI Usage Monitor\licenses'
    New-Item $docs -ItemType Directory -Force | Out-Null
    foreach ($file in @('LICENSE', 'TRADEMARKS.md', 'THIRD_PARTY_NOTICES.md')) {
        Copy-Item -LiteralPath (Join-Path $unpacked $file) -Destination $docs -Force
    }
    Copy-Item -LiteralPath (Join-Path $unpacked 'ai-monitor-agent.exe') -Destination $exe -Force

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (($userPath -split ';') -notcontains $installDir) {
        $updated = (@($userPath, $installDir) | Where-Object { $_ }) -join ';'
        [Environment]::SetEnvironmentVariable('Path', $updated, 'User')
    }
    if (($env:Path -split ';') -notcontains $installDir) { $env:Path += ";$installDir" }
    & $exe version
    if ($LASTEXITCODE -ne 0) { throw 'Installed Agent could not run.' }
    if ($HubUrl) {
        & $exe enroll --hub $HubUrl --org $Organization --key $HubKey --token $EnrollToken
        if ($LASTEXITCODE -ne 0) { throw 'Agent was installed, but Hub pairing failed.' }
        Write-Output "Installed and paired $exe."
    } else {
        Write-Output "Installed $tag at $exe."
    }
} finally {
    Remove-Item -LiteralPath $work -Recurse -Force
}

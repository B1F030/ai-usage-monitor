#!/bin/sh
# SPDX-License-Identifier: SUL-1.0
set -eu

dist="$(pwd)/dist"
assets="$dist/agent-release"
mkdir -p "$assets"
# A signature is tied to the previous archives. Packaging never retains it.
rm -f "$assets/agent-update.json"
for target in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64 windows-arm64; do
    dir="$dist/agent/$target"
    case "$target" in
        windows-*)
            rm -f "$assets/ai-monitor-agent-$target.zip"
            (cd "$dir" && zip -q "$assets/ai-monitor-agent-$target.zip" ai-monitor-agent.exe LICENSE TRADEMARKS.md THIRD_PARTY_NOTICES.md)
            ;;
        *)
            tar -czf "$assets/ai-monitor-agent-$target.tar.gz" -C "$dir" ai-monitor-agent LICENSE TRADEMARKS.md THIRD_PARTY_NOTICES.md
            ;;
    esac
done
(
    cd "$assets"
    if command -v sha256sum >/dev/null; then
        sha256sum ai-monitor-agent-* > SHA256SUMS
    else
        shasum -a 256 ai-monitor-agent-* > SHA256SUMS
    fi
)
cp internal/agentinstall/install-agent.sh internal/agentinstall/install-agent.ps1 "$assets/"

#!/bin/sh
# SPDX-License-Identifier: SUL-1.0
set -eu

build_version=${AICM_AGENT_BUILD_VERSION:-dev}
release_sequence=${AICM_AGENT_RELEASE_SEQUENCE:-}
public_key=${AICM_AGENT_UPDATE_PUBLIC_KEY:-}
repository=${AICM_AGENT_UPDATE_GITHUB_REPO:-}
case "$build_version" in
    *[!A-Za-z0-9._-]*) echo 'Invalid Agent build version' >&2; exit 1 ;;
esac
version_package=github.com/B1F030/ai-usage-monitor/internal/version
flags="-X $version_package.Version=$build_version"
if [ -n "$repository" ]; then
    case "$repository" in
        *[!A-Za-z0-9/._-]*) echo 'Invalid GitHub release repository' >&2; exit 1 ;;
    esac
    [ -z "$release_sequence$public_key" ] || { echo 'Choose one Agent update trust source' >&2; exit 1; }
    release_sequence=$(go run ./cmd/ai-usage-monitor-release -github -sequence-only -version "$build_version")
    flags="$flags -X $version_package.AgentReleaseSequence=$release_sequence -X $version_package.AgentUpdateRepository=$repository"
elif [ -n "$release_sequence$public_key" ]; then
    case "$release_sequence" in
        ''|0|0*|*[!0-9]*) echo 'Set a positive Agent release sequence' >&2; exit 1 ;;
    esac
    case "$public_key" in
        ''|*[!A-Za-z0-9+/=]*) echo 'Set the Agent update public key in Base64' >&2; exit 1 ;;
    esac
    [ "${#public_key}" -eq 44 ] || { echo 'Invalid Ed25519 public key length' >&2; exit 1; }
    flags="$flags -X $version_package.AgentReleaseSequence=$release_sequence -X $version_package.AgentUpdateKey=$public_key"
fi

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
    system=${target%/*}
    arch=${target#*/}
    dir="dist/agent/$system-$arch"
    binary=ai-monitor-agent
    if [ "$system" = windows ]; then binary="$binary.exe"; fi
    mkdir -p "$dir"
    CGO_ENABLED=0 GOOS="$system" GOARCH="$arch" go build -trimpath -ldflags "$flags" -o "$dir/$binary" ./cmd/ai-usage-monitor-agent
    cp LICENSE THIRD_PARTY_NOTICES.md TRADEMARKS.md README.md "$dir/"
    (
        cd "$dir"
        if command -v sha256sum >/dev/null; then
            sha256sum "$binary" > SHA256SUMS
        else
            shasum -a 256 "$binary" > SHA256SUMS
        fi
    )
done

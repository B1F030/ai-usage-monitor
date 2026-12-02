#!/bin/sh
# SPDX-License-Identifier: SUL-1.0
set -eu

repo=${AICM_AGENT_RELEASE_REPO:-B1F030/ai-usage-monitor}
uninstall=false
if [ "$#" -eq 1 ] && [ "$1" = uninstall ]; then
    uninstall=true
    shift
fi
case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux)  os=linux ;;
    *) printf '%s\n' 'Use the PowerShell installer on Windows.' >&2; exit 1 ;;
esac
case "$(uname -m)" in
    arm64|aarch64) arch=arm64 ;;
    x86_64|amd64)  arch=amd64 ;;
    *) printf '%s\n' 'Unsupported CPU. Use an ARM64 or x86-64 system.' >&2; exit 1 ;;
esac

install_dir="$HOME/.local/bin"
install_name=aum-agent
archive="ai-monitor-agent-$os-$arch.tar.gz"
hub=
if [ "$#" -eq 4 ]; then
    hub=$1
    org=$2
    key=$3
    token=$4
    case "$token" in ''|*[!A-Za-z0-9_-]*) exit 2 ;; esac
    case "$org" in ''|*[!a-fA-F0-9-]*) exit 2 ;; esac
    case "$hub" in
        https://*) protocol=https ;;
        http://localhost:*|http://localhost/*|http://127.0.0.1:*|http://127.0.0.1/*|http://\\[::1\\]:*|http://\\[::1\\]/*|http://localhost|http://127.0.0.1|http://\\[::1\\]) protocol=http ;;
        *) printf '%s\n' 'Hub installation requires HTTPS.' >&2; exit 2 ;;
    esac
elif [ "$#" -eq 0 ]; then
    if ! command -v gh >/dev/null; then
        printf '%s\n' 'Install GitHub CLI (gh), sign in with gh auth login, and retry.' >&2
        exit 1
    fi
    tag=$(gh release view --repo "$repo" --json tagName --jq .tagName)
    case "$tag" in
        agent-v[0-9]*) ;;
        *) printf '%s\n' 'No trusted Agent release tag was returned.' >&2; exit 1 ;;
    esac
else
    printf '%s\n' 'Expected Hub URL, organization ID, public key and enrollment token.' >&2
    exit 2
fi

work=$(mktemp -d)
staged=
cleanup() {
    if [ -n "$staged" ]; then rm -f "$staged"; fi
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
if [ -n "$hub" ]; then
    for file in "$archive" SHA256SUMS; do
        printf 'header = "Authorization: Bearer %s"\nheader = "X-AI-Monitor-Org: %s"\n' "$token" "$org" |
            curl --disable --fail --silent --show-error --location --max-redirs 0 --proto "=$protocol" --config - --output "$work/$file" "$hub/api/agent/release/$file"
    done
else
    gh release download "$tag" --repo "$repo" --pattern "$archive" --pattern SHA256SUMS --dir "$work"
fi

expected=$(awk -v name="$archive" '$2 == name {print $1}' "$work/SHA256SUMS")
if command -v sha256sum >/dev/null; then
    actual=$(sha256sum "$work/$archive")
else
    actual=$(shasum -a 256 "$work/$archive")
fi
actual=${actual%% *}
if [ "$expected" != "$actual" ]; then
    printf '%s\n' 'Agent archive SHA-256 verification failed.' >&2
    exit 1
fi

tar -xzf "$work/$archive" -C "$work" ai-monitor-agent LICENSE TRADEMARKS.md THIRD_PARTY_NOTICES.md
if [ "$uninstall" = true ]; then
    "$work/ai-monitor-agent" uninstall
    exit 0
fi
docs="$HOME/.local/share/ai-usage-monitor-agent"
mkdir -p "$install_dir" "$docs"
install -m 644 "$work/LICENSE" "$work/TRADEMARKS.md" "$work/THIRD_PARTY_NOTICES.md" "$docs/"
staged=$(mktemp "$install_dir/.$install_name.XXXXXX")
install -m 755 "$work/ai-monitor-agent" "$staged"
mv -f "$staged" "$install_dir/$install_name"
staged=
"$install_dir/$install_name" version
if [ -n "$hub" ]; then
    "$install_dir/$install_name" enroll --hub "$hub" --org "$org" --key "$key" --token "$token"
    printf '%s\n' "Installed and paired $install_dir/$install_name."
else
    printf '%s\n' "Installed $tag at $install_dir/$install_name."
fi

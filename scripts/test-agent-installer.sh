#!/bin/sh
# SPDX-License-Identifier: SUL-1.0
set -eu

assets=$(cd "$1" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
work=$(cd "$work" && pwd -P)
mkdir -p "$work/bin" "$work/home"
cat > "$work/bin/gh" <<'SH'
#!/bin/sh
set -eu
case "$2" in
    view) printf '%s\n' agent-v0.1.0 ;;
    download)
        shift 3
        pattern=
        dir=
        while [ "$#" -gt 0 ]; do
            case "$1" in
                --pattern)
                    if [ "$2" != SHA256SUMS ]; then pattern=$2; fi
                    shift 2 ;;
                --dir) dir=$2; shift 2 ;;
                --repo) shift 2 ;;
                *) exit 1 ;;
            esac
        done
        cp "$AGENT_TEST_ASSETS/$pattern" "$AGENT_TEST_ASSETS/SHA256SUMS" "$dir/"
        if [ "${AGENT_TEST_TAMPER:-}" = yes ]; then printf x >> "$dir/$pattern"; fi
        ;;
    *) exit 1 ;;
esac
SH
chmod +x "$work/bin/gh"
export AGENT_TEST_ASSETS="$assets"
export PATH="$work/bin:$PATH"
export HOME="$work/home"
export XDG_CONFIG_HOME="$HOME/.config"
unset AICM_AGENT_DATA AICM_AGENT_HOME CLAUDE_CONFIG_DIR
sh internal/agentinstall/install-agent.sh
exe="$HOME/.local/bin/aum-agent"
test -x "$exe"
test -f "$HOME/.local/share/ai-usage-monitor-agent/LICENSE"
cp "$exe" "$work/original"
if AGENT_TEST_TAMPER=yes sh internal/agentinstall/install-agent.sh; then
    printf '%s\n' 'A damaged archive was accepted.' >&2
    exit 1
fi
cmp "$exe" "$work/original"

mkdir -p "$HOME/.config"
printf 'legacy' > "$HOME/.local/bin/aicm-agent"
printf 'legacy' > "$HOME/.local/bin/ai-monitor-agent"
printf 'legacy' > "$HOME/.local/bin/ai-usage-monitor-agent"
printf 'keep' > "$HOME/.local/bin/unrelated"
if AGENT_TEST_TAMPER=yes sh internal/agentinstall/install-agent.sh uninstall; then
    printf '%s\n' 'A damaged uninstall archive was accepted.' >&2
    exit 1
fi
cmp "$exe" "$work/original"
sh internal/agentinstall/install-agent.sh uninstall
sh internal/agentinstall/install-agent.sh uninstall
test ! -e "$exe"
test ! -e "$HOME/.local/bin/aicm-agent"
test ! -e "$HOME/.local/bin/ai-monitor-agent"
test ! -e "$HOME/.local/bin/ai-usage-monitor-agent"
test -f "$HOME/.local/bin/unrelated"

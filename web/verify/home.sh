#!/bin/bash
# The home that the test's hub and host agents have: Claude Code, Codex and Antigravity pointed at the
# stand-in, two made-up conversations and the hub's settings. Says the number of the last
# question of each conversation.
# Usage: home.sh HOME ASSETS CLAUDE CODEX AGY NODE CONVERSATION_MJS API_PORT LISTEN PUBLIC_PORT BIG_MIB BIG_SESSION SMALL_SESSION
set -eu
umask 077
home=$1 assets=$2 claude=$3 codex=$4 agy=$5 node=$6 conversation=$7 api=$8 listen=$9 front=${10} mib=${11} big=${12} small=${13}
tmp=${home%/*}/tmp
mkdir -p "$home/.local/bin" "$home/.local/share" "$home/.local/state" "$home/.cache" "$home/.config/noclip" "$home/work" "$tmp"

# Claude Code, with a dummy key and a proxy that leads nowhere else.
cat >"$home/.local/bin/claude" <<WRAPPER
#!/bin/sh
export ANTHROPIC_BASE_URL=http://127.0.0.1:$api ANTHROPIC_API_KEY=noclip-verify-dummy
export HTTP_PROXY=http://127.0.0.1:$api HTTPS_PROXY=http://127.0.0.1:$api NO_PROXY=127.0.0.1,localhost
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 DISABLE_TELEMETRY=1 DISABLE_ERROR_REPORTING=1 CLAUDE_CODE_TMPDIR=$tmp
exec $claude "\$@"
WRAPPER
chmod 700 "$home/.local/bin/claude"

# Codex likewise, with the links that its installer makes.
standalone=$home/.codex/packages/standalone
mkdir -p "$home/.codex/app-server-daemon" "$standalone/releases"
ln -s "${codex%/bin/codex}" "$standalone/releases/pinned"
ln -s "$standalone/releases/pinned" "$standalone/current"
ln -s "$standalone/current/bin/codex" "$home/.local/bin/codex"
echo '{"updater":{"autoUpdateEnabled":false}}' >"$home/.codex/app-server-daemon/settings.json"
printf '%s\n' {HTTP,HTTPS,ALL}_PROXY=http://127.0.0.1:$api NO_PROXY=127.0.0.1,localhost >"$home/.codex/.env"
echo "Instructions for every project." >"$home/.codex/AGENTS.md"
cat >"$home/.codex/config.toml" <<TOML
model = "stand-in"
model_provider = "stand-in"
check_for_update_on_startup = false
[model_providers.stand-in]
name = "Stand-in"
wire_api = "responses"
base_url = "http://127.0.0.1:$api/v1"
[analytics]
enabled = false
[feedback]
enabled = false
[otel]
exporter = "none"
trace_exporter = "none"
metrics_exporter = "none"
TOML

# And Antigravity, which takes a dummy key for Gemini's API instead of a login.
data=$home/.gemini/antigravity-cli
mkdir -p "$data/cache"
cat >"$home/.local/bin/agy" <<WRAPPER
#!/bin/sh
export GEMINI_API_KEY=noclip-verify-dummy GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:$api AGY_CLI_DISABLE_AUTO_UPDATE=true
export HTTP_PROXY=http://127.0.0.1:$api HTTPS_PROXY=http://127.0.0.1:$api NO_PROXY=127.0.0.1,localhost
exec $agy "\$@"
WRAPPER
chmod 700 "$home/.local/bin/agy"
echo '{"modelProvider":"gemini","enableTelemetry":false}' >"$data/settings.json"
echo '{"onboardingComplete":true}' >"$data/cache/onboarding.json"

cat >"$home/.config/noclip/noclip.toml" <<TOML
listen = "$listen"
public_url = "http://127.0.0.1:$front"
assets = "$assets"
host_agents = true
TOML

project=$home/.claude/projects/$(printf %s "$home/work" | tr -c 'a-zA-Z0-9' -)
mkdir -p "$project"
last_big=$("$node" "$conversation" "$project/$big.jsonl" "$mib" "$big" "$home/work")
last_small=$("$node" "$conversation" "$project/$small.jsonl" 3 "$small" "$home/work")
echo "$last_big $last_small"

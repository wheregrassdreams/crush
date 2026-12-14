#!/usr/bin/env bash
#
# Build the ACP frontend with the locally installed Go, watch Go sources, and
# restart the TUI in a dedicated Rex pane on every successful rebuild.
#
# The repository's go.mod is left untouched. The build uses a temporary
# modfile whose go directive is lowered to match the local toolchain.

set -euo pipefail

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
binary=/tmp/crush-dev
modfile=/tmp/crush-dev.mod
sumfile=/tmp/crush-dev.sum
pane_state="${TMPDIR:-/tmp}/crush-dev-pane-${UID}.id"

pane_opt=${REX_DEV_PANE:-}
interval=0.5
once=0
no_rex=0
stop_on_exit=0
dev_pane=""
running=1

log() {
	printf '[dev-acp] %s\n' "$*"
}

die() {
	printf '[dev-acp] error: %s\n' "$*" >&2
	exit 1
}

usage() {
	cat <<'EOF'
Usage: scripts/dev-acp.sh [options]

Build the ACP frontend, watch Go sources, and restart `crush acp` in a Rex
pane after each successful build. Build failures leave the running TUI alone.

Options:
  --pane BLOCK        Reuse this Rex block instead of the saved/new split.
                      Defaults to $REX_DEV_PANE when set.
  --interval SECONDS  Poll interval for file changes (default: 0.5).
  --once              Build once, restart the TUI, and exit.
  --no-rex            Do not touch Rex; print the restart command instead.
  --stop              On exit, interrupt the TUI in the dev pane. By default
                      the pane and its TUI are left running.
  -h, --help          Show this help.

Environment:
  REX_DEV_PANE        Same as --pane.
  REX_BLOCK           Pane to split beside when creating the dev pane. When
                      unset, the split is created in the current Rex session.

Pane state is saved in ${TMPDIR:-/tmp}/crush-dev-pane-<uid>.id. The build
always writes /tmp/crush-dev and never modifies this repository's go.mod.
EOF
}

on_signal() {
	running=0
	printf '\n'
	log "signal received; stopping watcher"
}

stop_dev_pane() {
	[[ -n $dev_pane ]] || return 0
	[[ $dev_pane != "${REX_BLOCK:-}" ]] || return 0
	local screen
	screen=$(rex block call -b "$dev_pane" modes 2>/dev/null |
		jq -r '.screen // empty' 2>/dev/null) || screen=""
	if [[ $screen == alternate ]]; then
		rex send-key -b "$dev_pane" ctrl+c >/dev/null 2>&1 || true
		log "interrupted TUI in pane $dev_pane"
	else
		log "pane $dev_pane is not running the TUI; leaving it"
	fi
}

cleanup() {
	if [[ $stop_on_exit -eq 1 && $no_rex -eq 0 ]]; then
		stop_dev_pane
	fi
}

trap on_signal INT TERM
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
	case $1 in
	-h | --help)
		usage
		exit 0
		;;
	--pane)
		[[ $# -ge 2 ]] || die "--pane requires a block"
		pane_opt=$2
		shift 2
		;;
	--pane=*)
		pane_opt=${1#*=}
		shift
		;;
	--interval)
		[[ $# -ge 2 ]] || die "--interval requires a number"
		interval=$2
		shift 2
		;;
	--interval=*)
		interval=${1#*=}
		shift
		;;
	--once)
		once=1
		shift
		;;
	--no-rex)
		no_rex=1
		shift
		;;
	--stop)
		stop_on_exit=1
		shift
		;;
	*)
		die "unknown option: $1 (try --help)"
		;;
	esac
done

[[ $interval =~ ^[0-9]+([.][0-9]+)?$ ]] || die "--interval must be a positive number"
awk -v v="$interval" 'BEGIN { exit !(v > 0) }' || die "--interval must be greater than zero"

if [[ $no_rex -eq 0 ]]; then
	command -v rex >/dev/null 2>&1 || die "rex not found; use --no-rex to build without Rex"
	command -v jq >/dev/null 2>&1 || die "jq not found; required to read Rex output"
fi

fingerprint() {
	(
		cd "$repo"
		find . \( -name .git -o -name .crush \) -prune -o \
			-type f \( -name '*.go' -o -name go.mod -o -name go.sum \) \
			-not -name '*.test' -printf '%T@ %s %p\n' |
			LC_ALL=C sort |
			sha256sum |
			cut -d' ' -f1
	)
}

build_once() {
	cp "$repo/go.mod" "$modfile"
	cp "$repo/go.sum" "$sumfile"
	# The local toolchain is Go 1.27.3 while go.mod asks for 1.27.4.
	sed -i -E 's/^go 1\.27\.[0-9]+$/go 1.27.3/' "$modfile"
	if ! grep -q '^go 1\.27\.3$' "$modfile"; then
		log "warning: no go 1.27.x directive found to lower in $modfile"
	fi
	(
		cd "$repo"
		CGO_ENABLED=0 go build -modfile="$modfile" -o "$binary" .
	)
}

resolve_pane() {
	local pane=$1 out
	out=$(rex block inspect "$pane" 2>/dev/null) || return 1
	printf '%s' "$out" | jq -er '.block.block_id'
}

create_pane() {
	local -a cmd=(rex split --split=right --json)
	# Without -b Rex creates the split in the current session.
	if [[ -n ${REX_BLOCK:-} ]]; then
		cmd+=(-b "$REX_BLOCK")
	fi
	local out
	out=$("${cmd[@]}") || die "failed to create a Rex split"
	dev_pane=$(printf '%s' "$out" | jq -er '.block_ids[0]') ||
		die "Rex split returned no block ID"
	printf '%s\n' "$dev_pane" >"$pane_state" 2>/dev/null ||
		log "warning: could not write $pane_state"
	log "created dev pane $dev_pane"
	# Give the new shell a moment to start before typing into it.
	sleep 0.3
}

ensure_pane() {
	[[ -z $dev_pane ]] || return 0
	local candidate=""
	if [[ -n $pane_opt ]]; then
		candidate=$pane_opt
	elif [[ -f $pane_state ]]; then
		candidate=$(<"$pane_state")
	fi

	if [[ -n $candidate ]]; then
		local resolved=""
		if resolved=$(resolve_pane "$candidate"); then
			if [[ $resolved == "${REX_BLOCK:-}" ]]; then
				if [[ -n $pane_opt ]]; then
					die "refusing to use your own pane ($resolved); pass another --pane"
				fi
				log "saved pane is this session's own pane; creating a new split"
			else
				dev_pane=$resolved
				log "reusing dev pane $dev_pane"
				return 0
			fi
		else
			log "pane $candidate is gone; creating a new split"
		fi
	fi

	create_pane
}

restart_tui() {
	local run_cmd
	printf -v run_cmd 'cd %q && %q acp' "$repo" "$binary"

	if [[ $no_rex -eq 1 ]]; then
		log "restart command: $run_cmd"
		return 0
	fi

	ensure_pane
	local screen=""
	screen=$(rex block call -b "$dev_pane" modes 2>/dev/null |
		jq -r '.screen // empty' 2>/dev/null) || screen=""

	if [[ $screen == alternate ]]; then
		log "interrupting TUI in pane $dev_pane"
		rex send-key -b "$dev_pane" ctrl+c >/dev/null 2>&1 || true
		sleep 0.2
		rex send-key -b "$dev_pane" ctrl+c >/dev/null 2>&1 || true
		sleep 0.4
	fi

	rex send --submit -b "$dev_pane" "$run_cmd" >/dev/null ||
		die "failed to send restart command to pane $dev_pane"
	log "restarted TUI in pane $dev_pane"
}

run_build_and_restart() {
	if build_once; then
		log "build ok: $binary"
		restart_tui
		return 0
	fi
	log "build failed; keeping the previous TUI"
	return 1
}

log "repository: $repo"

if [[ $once -eq 1 ]]; then
	log "building once"
	if ! run_build_and_restart; then
		exit 1
	fi
	exit 0
fi

log "initial build"
run_build_and_restart || true

last_fp=$(fingerprint)
log "watching for changes (interval ${interval}s)"

while [[ $running -eq 1 ]]; do
	sleep "$interval" || true
	[[ $running -eq 1 ]] || break

	current_fp=$(fingerprint)
	[[ $current_fp != "$last_fp" ]] || continue

	log "change detected; rebuilding"
	run_build_and_restart || true
	# Edits made while building are folded into the next poll.
	last_fp=$(fingerprint)
done

log "stopped watching"

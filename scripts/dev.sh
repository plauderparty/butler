#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
#
# Run the production-like Compose stack with live source reload. While it is
# running, follow the logs of every container in the stack. The first
# interrupt stops the containers gracefully; a second interrupt, or the stop
# timeout, kills whatever is still running.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

DOCKER="${DOCKER:-docker}"
DEV_STOP_TIMEOUT="${DEV_STOP_TIMEOUT:-30}"
DEV_LOG_TAIL="${DEV_LOG_TAIL:-100}"
COMPOSE=("$DOCKER" compose -f docker-compose.yml -f docker-compose.dev.yml)
DEV_LABEL='com.plauderparty.butler.dev'
POLL_SECONDS=0.1

phase=running
signals=0
logs_pid=""
stop_pid=""
stop_started_at=0
stop_status=0
exit_status=0

log() {
  printf 'dev: %s\n' "$*" >&2
}

die() {
  log "$*"
  exit 1
}

validate_non_negative_integer() {
  local name="$1" value="$2"
  case "$value" in
    ''|*[!0-9]*) die "$name must be a non-negative integer" ;;
  esac
}

validate_non_negative_integer DEV_STOP_TIMEOUT "$DEV_STOP_TIMEOUT"
validate_non_negative_integer DEV_LOG_TAIL "$DEV_LOG_TAIL"
if [ "$DEV_STOP_TIMEOUT" -eq 0 ]; then
  die "DEV_STOP_TIMEOUT must be greater than zero"
fi
DEV_STOP_TIMEOUT=$((10#$DEV_STOP_TIMEOUT))

compose() {
  "${COMPOSE[@]}" "$@"
}

on_signal() {
  signals=$((signals + 1))
}
trap on_signal INT TERM HUP

pid_is_running() {
  kill -0 "$1" 2>/dev/null
}

# Put long-running children in their own process group. A terminal Ctrl+C
# then reaches only this script, so the log follower and an in-flight graceful
# stop keep running while the signal handler decides what to do next.
STARTED_PID=""
start_background() {
  set -m
  "$@" &
  STARTED_PID=$!
  set +m
}

# Refuse to take over a stack that was not started by make dev. Stopped
# containers are included because Compose would recreate them as dev services.
preflight() {
  command -v "$DOCKER" >/dev/null 2>&1 || die "docker is required"
  local existing id label
  if ! existing="$(compose ps --all -q)"; then
    die "cannot inspect the Compose project; is the Docker daemon running?"
  fi
  while IFS= read -r id; do
    [ -n "$id" ] || continue
    label="$("$DOCKER" inspect --format "{{ index .Config.Labels \"$DEV_LABEL\" }}" "$id" 2>/dev/null || true)"
    if [ "$label" != "true" ]; then
      die "the Compose project already has non-dev containers; run 'make down' first"
    fi
  done <<< "$existing"
}

# Run a command in the background so terminal interrupts cannot abort it, then
# wait for it while still allowing the signal handler to update the state.
run_uninterruptible() {
  start_background "$@"
  local pid=$STARTED_PID status=0
  while pid_is_running "$pid"; do
    sleep "$POLL_SECONDS"
  done
  wait "$pid" || status=$?
  return "$status"
}

kill_running_containers() {
  local output id
  local -a ids=()
  if ! output="$(compose ps -q)"; then
    log "could not list running containers to kill"
    return 1
  fi
  while IFS= read -r id; do
    [ -n "$id" ] && ids+=("$id")
  done <<< "$output"
  [ "${#ids[@]}" -gt 0 ] || return 0
  run_uninterruptible "$DOCKER" kill "${ids[@]}"
}

# Give the log follower a moment to consume the final container output before
# terminating it. It normally exits on its own once all containers stop.
stop_log_follower() {
  [ -n "$logs_pid" ] || return 0
  local i
  for ((i = 0; i < 10; i++)); do
    pid_is_running "$logs_pid" || break
    sleep "$POLL_SECONDS"
  done
  if pid_is_running "$logs_pid"; then
    kill -TERM "$logs_pid" 2>/dev/null || true
    for ((i = 0; i < 10; i++)); do
      pid_is_running "$logs_pid" || break
      sleep "$POLL_SECONDS"
    done
  fi
  if pid_is_running "$logs_pid"; then
    kill -KILL "$logs_pid" 2>/dev/null || true
  fi
  wait "$logs_pid" 2>/dev/null || true
  logs_pid=""
}

settle_stop_command() {
  [ -n "$stop_pid" ] || return 0
  local i
  for ((i = 0; i < 10; i++)); do
    pid_is_running "$stop_pid" || break
    sleep "$POLL_SECONDS"
  done
  if pid_is_running "$stop_pid"; then
    kill -TERM "$stop_pid" 2>/dev/null || true
    sleep "$POLL_SECONDS"
  fi
  if pid_is_running "$stop_pid"; then
    kill -KILL "$stop_pid" 2>/dev/null || true
  fi
  wait "$stop_pid" 2>/dev/null || true
  stop_pid=""
}

preflight

if ! compose up -d --build; then
  log "startup failed; stopping any containers that were created"
  exit_status=1
  phase=stopping
elif [ "$signals" -gt 0 ]; then
  log "startup interrupted; stopping containers gracefully"
  phase=stopping
else
  start_background "${COMPOSE[@]}" logs -f --tail="$DEV_LOG_TAIL"
  logs_pid=$STARTED_PID
fi

while [ "$phase" != "finishing" ]; do
  if [ "$phase" = "running" ] && [ "$signals" -gt 0 ]; then
    phase=stopping
    log "stopping containers gracefully (interrupt again to kill immediately)"
  fi

  if [ "$phase" = "running" ] && ! pid_is_running "$logs_pid"; then
    wait "$logs_pid" 2>/dev/null || true
    logs_pid=""
    log "log stream ended; stopping containers"
    phase=stopping
  fi

  if [ "$phase" = "stopping" ]; then
    if [ -z "$stop_pid" ] && [ "$stop_started_at" -eq 0 ]; then
      stop_started_at=$SECONDS
      start_background "${COMPOSE[@]}" stop
      stop_pid=$STARTED_PID
    fi

    if [ -n "$stop_pid" ] && ! pid_is_running "$stop_pid"; then
      wait "$stop_pid" || stop_status=$?
      stop_pid=""
      if [ "$stop_status" -ne 0 ]; then
        log "graceful stop failed; killing remaining containers"
        kill_running_containers || true
      fi
      phase=finishing
      break
    fi

    if [ "$signals" -ge 2 ]; then
      log "second interrupt; killing containers"
      kill_running_containers || true
      phase=finishing
      break
    fi

    if [ "$SECONDS" -ge $((stop_started_at + DEV_STOP_TIMEOUT)) ]; then
      log "graceful stop timed out after ${DEV_STOP_TIMEOUT}s; killing containers"
      kill_running_containers || true
      phase=finishing
      break
    fi
  fi

  sleep "$POLL_SECONDS"
done

stop_log_follower
settle_stop_command

exit "$exit_status"

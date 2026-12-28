#!/usr/bin/env bash
#
# Activates an uploaded release on the host and puts the previous one back when
# the new one does not work.
#
# The deploy workflow uploads api, worker and migrate to a directory of its run in
# APP_DIR/bin and pipes this script over SSH:
#
#   ssh user@host 'UPLOAD=upload.<run> bash -s' < deploy/release.sh
#
# Without UPLOAD the programs are bin/{api,worker,migrate}.new.
#
# Steps:
#   1. migrate.new up. When it fails nothing else has changed: the running
#      release keeps running.
#      Nor does anything change while Redis is away, since the API needs it to start.
#   2. Keep the current binaries as bin/*.prev, move the new ones into place and
#      restart the services. Nothing is replaced when the new ones are the same
#      and the services are healthy.
#   3. Wait until /health/ready answers 200, then watch both services for a while.
#   4. When step 2 or 3 fails: restore bin/*.prev, restart, check again, and exit
#      with an error. The rejected binaries stay as bin/*.failed.
#
# Migrations are not rolled back. By policy they only add to the schema, so the
# previous release works with the new one (docs/ops/RUNBOOK.md, "Release and
# rollback").
#
# Exit codes: 0 released; 1 not released, the previous release runs; 2 not
# released and the previous release is not healthy either: act now.
#
# The output ends up in the log of a public repository. It therefore never
# contains service logs, response bodies, database errors or configuration
# values.

set -euo pipefail

APP_DIR=${APP_DIR:-/opt/toko-api}
API_SERVICE=${API_SERVICE:-toko-api}
WORKER_SERVICE=${WORKER_SERVICE:-toko-worker}
SYSTEMCTL=${SYSTEMCTL:-sudo systemctl}
# Reading a service's restart counter needs no privileges.
SYSTEMCTL_SHOW=${SYSTEMCTL_SHOW:-systemctl}
# Port of the API on this host. Default: PORT in APP_DIR/.env, else 8080.
HEALTH_PORT=${HEALTH_PORT:-}
# The directory below bin/ with the programs of this run. Another run can upload meanwhile.
UPLOAD=${UPLOAD:-}
# Replaces the whole URL, for an API that does not listen on localhost.
HEALTH_URL=${HEALTH_URL:-}
# How long the API may take to become ready, and how long both services are
# watched after that (seconds).
HEALTH_TIMEOUT=${HEALTH_TIMEOUT:-60}
STABLE_SECONDS=${STABLE_SECONDS:-15}
POLL_INTERVAL=${POLL_INTERVAL:-1}
# How long the API may be not ready at the end, and how long to wait for another release.
READY_SECONDS=${READY_SECONDS:-10}
LOCK_SECONDS=${LOCK_SECONDS:-1200}
# After several crashes systemd refuses to start a service for 10 seconds
# (StartLimitIntervalSec), also the release before it.
RESTART_RETRY_SECONDS=${RESTART_RETRY_SECONDS:-11}

BINARIES=(api worker migrate)

# A lost connection must not stop the script half way: output is best effort.
log() { printf '%s\n' "$*" 2>/dev/null || true; }

die() {
  log "ERROR: $*"
  exit 1
}

# env_port prints PORT from the service's environment file.
env_port() {
  [ -r .env ] || return 0
  sed -n 's/^[[:space:]]*\(export[[:space:]]\{1,\}\)\{0,1\}PORT[[:space:]]*=[[:space:]]*//p' .env |
    tail -n 1 | sed 's/[[:space:]]*#.*$//' | tr -d "\"' \r:"
}

health_url() {
  if [ -n "$HEALTH_URL" ]; then
    printf '%s' "$HEALTH_URL"
    return
  fi
  local port=${HEALTH_PORT:-$(env_port)}
  port=${port:-8080}
  [[ $port =~ ^[0-9]{1,5}$ ]] || return 1
  printf 'http://127.0.0.1:%s/health/ready' "$port"
}

ready() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -o /dev/null --max-time 5 "$URL" >/dev/null 2>&1
  else
    wget -q -O /dev/null -T 5 -t 1 "$URL" >/dev/null 2>&1
  fi
}

# redis_away tells whether the running API says that Redis does not answer. It goes on
# without Redis, but none starts without it.
redis_away() {
  local body
  if command -v curl >/dev/null 2>&1; then
    body=$(curl -s --max-time 5 "$URL" 2>/dev/null) || true
  else
    # The release before this one answers 503 while Redis is away.
    body=$(wget -q --content-on-error -O - -T 5 -t 1 "$URL" 2>/dev/null) || true
  fi
  [[ $body == *'"redis":"'* && $body != *'"redis":"ok"'* ]]
}

active() { $SYSTEMCTL is-active --quiet "$1" </dev/null; }

# restarts prints how often systemd restarted the services by itself, or
# nothing useful when it cannot tell; the numbers are only compared.
restarts() {
  $SYSTEMCTL_SHOW show -p NRestarts --value "$API_SERVICE" "$WORKER_SERVICE" </dev/null 2>/dev/null | tr '\n' ' ' || true
}

restart_services() {
  local service
  for service in "$API_SERVICE" "$WORKER_SERVICE"; do
    log "Restarting $service"
    $SYSTEMCTL restart "$service" </dev/null && continue
    log "Restarting $service failed; trying again in ${RESTART_RETRY_SECONDS}s"
    sleep "$RESTART_RETRY_SECONDS"
    $SYSTEMCTL restart "$service" </dev/null || {
      log "Restarting $service failed"
      return 1
    }
  done
}

# healthy waits until the API is ready, then requires readiness and both
# services to hold for STABLE_SECONDS. A service that keeps crashing is either
# caught while it is not active or by its restart counter.
healthy() {
  local before deadline=$((SECONDS + HEALTH_TIMEOUT))
  before=$(restarts)
  until ready; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      log "The API was not ready within ${HEALTH_TIMEOUT}s"
      return 1
    fi
    sleep "$POLL_INTERVAL"
  done
  log "The API is ready; watching both services for ${STABLE_SECONDS}s"
  deadline=$((SECONDS + STABLE_SECONDS))
  while :; do
    local service
    for service in "$API_SERVICE" "$WORKER_SERVICE"; do
      if ! active "$service"; then
        log "$service does not stay active"
        return 1
      fi
    done
    [ "$SECONDS" -ge "$deadline" ] && break
    sleep "$POLL_INTERVAL"
  done
  if [ "$(restarts)" != "$before" ]; then
    log "A service crashed and was restarted"
    return 1
  fi
  # One probe can fail while every database connection is busy.
  deadline=$((SECONDS + READY_SECONDS))
  until ready; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      log "The API stopped being ready"
      return 1
    fi
    sleep "$POLL_INTERVAL"
  done
}

roll_back() {
  local name
  for name in "${BINARIES[@]}"; do
    if [ ! -f "bin/$name.prev" ]; then
      log "There is no previous $name binary to go back to"
      return 1
    fi
  done
  log "Putting the previous release back"
  for name in "${BINARIES[@]}"; do
    # bin/*.prev stays, so an interrupted rollback can be repeated.
    cp -p "bin/$name.prev" "bin/$name.tmp" || return 1
  done
  for name in "${BINARIES[@]}"; do
    mv -f "bin/$name" "bin/$name.failed" || return 1
    mv -f "bin/$name.tmp" "bin/$name" || return 1
  done
  restart_services && healthy
}

main() {
  # Finish what was started when the SSH connection breaks.
  trap '' HUP PIPE

  cd "$APP_DIR" || die "$APP_DIR does not exist"
  command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 ||
    die "curl or wget is needed for the health check"
  URL=$(health_url) || die "the port of the API is not a number: set HEALTH_PORT"

  # A cancelled workflow run leaves its script running. One release at a time.
  if command -v flock >/dev/null 2>&1; then
    exec 9>bin/release.lock
    flock -w "$LOCK_SECONDS" 9 || die "another release is still running on the host"
  fi

  local name
  if [ -n "$UPLOAD" ]; then
    [[ "$UPLOAD" =~ ^upload\.[0-9.]+$ ]] || die "UPLOAD must look like upload.<number>"
    for name in "${BINARIES[@]}"; do
      [ -s "bin/$UPLOAD/$name" ] || die "bin/$UPLOAD/$name was not uploaded"
    done
    for name in "${BINARIES[@]}"; do
      mv -f "bin/$UPLOAD/$name" "bin/$name.new"
    done
    rmdir "bin/$UPLOAD"
    # Those of runs that were cancelled before their release.
    find bin -maxdepth 1 -type d -name 'upload.*' -mtime +1 -exec rm -rf {} +
  fi
  for name in "${BINARIES[@]}"; do
    [ -s "bin/$name.new" ] || die "bin/$name.new was not uploaded"
    chmod +x "bin/$name.new"
  done

  log "Applying migrations"
  if ! ./bin/migrate.new up </dev/null >bin/migrate.log 2>&1; then
    die "the migration failed; the running release was not touched. Why: $APP_DIR/bin/migrate.log on the host. Recovery: RUNBOOK, \"Release and rollback\""
  fi
  log "$(tail -n 1 bin/migrate.log)"

  # A push that changes documents only builds the same binaries. bin/*.prev then has to stay
  # the release before, and nothing has to restart.
  local same=yes
  for name in "${BINARIES[@]}"; do
    cmp -s "bin/$name.new" "bin/$name" || same=no
  done
  # bin/released is there once the programs in bin/ have worked. Without it an earlier run
  # was interrupted, and the services may still run the release before. bin/activating is
  # there while programs are moved that nobody has seen working: bin/*.prev are the good ones.
  local worked=no
  if [ "$same" = yes ] && [ -f bin/released ]; then
    worked=yes
  fi
  if [ "$worked" = yes ] && healthy; then
    rm -f bin/api.new bin/worker.new bin/migrate.new
    log "Released: the programs are the same as before"
    return 0
  fi

  if redis_away; then
    die "Redis does not answer, and no release starts without it; the running one was not touched. Run the workflow again when Redis is back"
  fi

  log "Activating the new release"
  for name in "${BINARIES[@]}"; do
    if [ "$same" = no ] && [ -f "bin/$name" ] && [ ! -f bin/activating ]; then
      cp -p "bin/$name" "bin/$name.tmp"
      mv -f "bin/$name.tmp" "bin/$name.prev"
    fi
  done
  touch bin/activating
  rm -f bin/released
  for name in "${BINARIES[@]}"; do
    mv -f "bin/$name.new" "bin/$name"
  done

  if restart_services && healthy; then
    touch bin/released
    rm -f bin/*.failed bin/activating
    log "Released"
    return 0
  fi

  log "The new release does not work. Its logs: journalctl -u $API_SERVICE -u $WORKER_SERVICE"
  if [ "$worked" = yes ]; then
    # It worked before, so the cause is outside. The release before it would not help.
    touch bin/released
    rm -f bin/activating
    log "It is the release that ran before. Act now: RUNBOOK, \"Release and rollback\""
    exit 2
  fi
  if roll_back; then
    touch bin/released
    rm -f bin/activating
    log "The previous release runs again. Migrations stay applied; the previous release works with them."
    exit 1
  fi
  log "The previous release is not healthy either. Act now: RUNBOOK, \"Release and rollback\""
  exit 2
}

# The shell reads a piped script as it goes. Everything above is only defined,
# so nothing runs unless the script arrived completely.
main "$@"
exit 0

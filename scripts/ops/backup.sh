#!/usr/bin/env bash
#
# Writes a verified backup of the database:
#
#   DATABASE_URL=postgres://... BACKUP_DIR=/var/backups/toko scripts/ops/backup.sh
#
# Result: toko-<UTC time>.dump (pg_dump custom format), .rows (rows per table, from
# the same snapshot) and .sha256 (checksums of both). A file set is complete when
# its .sha256 exists. restore.sh reads all three.
#
# The files contain customer data. They are readable by the current user only;
# encrypt them before they leave the host (docs/ops/DISASTER_RECOVERY.md).
#
# Settings:
#   DATABASE_URL  database to back up; read from ENV_FILE when it is not set
#   ENV_FILE      default /opt/toko-api/.env
#   BACKUP_DIR    default ./backups
#   BACKUP_KEEP   number of file sets to keep, default 14; 0 keeps all

set -euo pipefail
umask 077

# shellcheck source=scripts/ops/pgurl.sh
. "$(dirname "${BASH_SOURCE[0]}")/pgurl.sh"

ENV_FILE=${ENV_FILE:-/opt/toko-api/.env}
BACKUP_DIR=${BACKUP_DIR:-./backups}
BACKUP_KEEP=${BACKUP_KEEP:-14}

need psql pg_dump pg_restore sha256sum
[[ $BACKUP_KEEP =~ ^[0-9]+$ ]] || fail "BACKUP_KEEP must be a number"
if [ -z "${DATABASE_URL:-}" ] && [ -r "$ENV_FILE" ]; then
  DATABASE_URL=$(sed -n 's/^\(export  *\)\{0,1\}DATABASE_URL=//p' "$ENV_FILE" | tail -n 1 | tr -d "\"'\r")
fi
[ -n "${DATABASE_URL:-}" ] || fail "set DATABASE_URL or ENV_FILE"
use_url "$DATABASE_URL"

mkdir -p "$BACKUP_DIR"
work=$(mktemp -d "$BACKUP_DIR/.partial.XXXXXX")
trap 'rm -rf "$work"' EXIT
name="toko-$(date -u +%Y%m%dT%H%M%SZ)"
[ ! -e "$BACKUP_DIR/$name.sha256" ] || fail "$name exists already"

# The rows are counted in the snapshot pg_dump reads, so the numbers match the
# dump although the shop keeps selling.
export PGURL DUMP="$work/$name.dump"
sql -F $'\t' <<SQL
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT pg_export_snapshot() AS snapshot \gset
\setenv SNAPSHOT :snapshot
\o '$work/$name.rows'
$count_rows
\o
\! pg_dump -Fc --no-owner --no-privileges --snapshot="\$SNAPSHOT" -f "\$DUMP" -d "\$PGURL" && touch "\$DUMP.ok"
COMMIT;
SQL
[ -f "$DUMP.ok" ] || fail "pg_dump failed"
# Reads the whole archive once.
pg_restore -f /dev/null "$DUMP" || fail "the dump cannot be read back"
[ -s "$work/$name.rows" ] || fail "the database has no tables"

(cd "$work" && sha256sum "$name.dump" "$name.rows" >"$name.sha256")
mv "$work/$name.dump" "$work/$name.rows" "$BACKUP_DIR/"
mv "$work/$name.sha256" "$BACKUP_DIR/" # last: it marks the set as complete

if [ "$BACKUP_KEEP" -gt 0 ]; then
  find "$BACKUP_DIR" -maxdepth 1 -type f -name 'toko-*Z.sha256' | sort -r | tail -n "+$((BACKUP_KEEP + 1))" |
    while IFS= read -r old; do
      rm -f -- "$old" "${old%.sha256}.dump" "${old%.sha256}.rows"
      printf 'removed %s\n' "$(basename "${old%.sha256}")"
    done
fi

printf 'backup of %s: %s: %s tables, %s rows, %s bytes\n' "$(sql -c 'SELECT current_database()')" "$BACKUP_DIR/$name.dump" \
  "$(wc -l <"$BACKUP_DIR/$name.rows")" "$(awk -F '\t' '{n += $2} END {print n}' "$BACKUP_DIR/$name.rows")" \
  "$(wc -c <"$BACKUP_DIR/$name.dump")"

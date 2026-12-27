#!/usr/bin/env bash
#
# Restores a backup made by backup.sh and checks the result:
#
#   TARGET_DATABASE_URL=postgres://... scripts/ops/restore.sh toko-<time>.dump
#
# The target database must exist and be empty. To overwrite a database, stop the
# API and the worker first and name it:
#
#   TARGET_DATABASE_URL=... scripts/ops/restore.sh --replace=<database> toko-<time>.dump
#
# --replace drops the schema "public" with everything in it. The restore runs in
# one transaction: when it fails, the target is left as it was.
#
# It refuses a dump without its .sha256 file or with a wrong checksum, and exits
# with an error when a table does not have the number of rows it had in the backup.

set -euo pipefail

# shellcheck source=scripts/ops/pgurl.sh
. "$(dirname "${BASH_SOURCE[0]}")/pgurl.sh"

replace="" dump=""
for arg in "$@"; do
  case $arg in
    --replace=?*) replace=${arg#--replace=} ;;
    -*) fail "unknown option $arg" ;;
    *) dump=$arg ;;
  esac
done
[ -n "$dump" ] || fail "usage: TARGET_DATABASE_URL=... $0 [--replace=<database>] <file>.dump"
[ -n "${TARGET_DATABASE_URL:-}" ] || fail "set TARGET_DATABASE_URL (DATABASE_URL is not used, on purpose)"
need psql pg_restore sha256sum

base=${dump%.dump}
[ -f "$dump" ] || fail "$dump does not exist"
[ -f "$base.sha256" ] || fail "$base.sha256 is missing: the backup is incomplete"
(cd "$(dirname "$dump")" && sha256sum --quiet --strict -c "$(basename "$base").sha256") ||
  fail "the checksum does not match: the backup is damaged, use another one"

use_url "$TARGET_DATABASE_URL"
database=$(sql -c "SELECT current_database()")
tables=$(sql -c "SELECT count(*) FROM $user_tables")
if [ "$tables" -gt 0 ] && [ "$replace" != "$database" ]; then
  fail "database \"$database\" has $tables tables. To drop them and restore, pass --replace=$database"
fi

printf 'restoring %s into database "%s"\n' "$(basename "$dump")" "$database"
# COMMIT is sent only after pg_restore delivered everything; until then a
# failure on either side rolls back.
{
  echo 'BEGIN;'
  if [ "$tables" -gt 0 ]; then
    echo 'DROP SCHEMA public CASCADE; CREATE SCHEMA public;'
  fi
  # The header of a newer pg_restore sets transaction_timeout, which servers before
  # version 17 do not know. 0 is the default anyway.
  pg_restore --no-owner --no-privileges -f - "$dump" |
    sed '1,/^SET client_encoding/{/^SET transaction_timeout = 0;$/d;}' && echo 'COMMIT;'
} | sql -q -o /dev/null || fail "the restore failed; the database was not changed"
[ "$(sql -c "SELECT count(*) FROM $user_tables")" -gt 0 ] || fail "the restore failed; the database was not changed"
sql -q -c ANALYZE

restored=$(sql -F $'\t' <<<"$count_rows")
if ! difference=$(diff "$base.rows" - <<<"$restored"); then
  printf '%s\n' "$difference" >&2
  fail "row counts differ from the backup (< backup, > restored)"
fi
printf '%s\n' "$restored" | awk -F '\t' '$2 > 0 {printf "%12d  %s\n", $2, $1}'
printf 'restored %s tables, %s rows; schema version %s\n' "$(wc -l <<<"$restored")" \
  "$(awk -F '\t' '{n += $2} END {print n}' <<<"$restored")" \
  "$(sql -c "SELECT version || CASE WHEN dirty THEN ' (dirty)' ELSE '' END FROM public.schema_migrations" 2>/dev/null || echo unknown)"

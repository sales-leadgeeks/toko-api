# shellcheck shell=bash
# Shared by backup.sh and restore.sh.

fail() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

need() {
  local tool
  for tool in "$@"; do
    command -v "$tool" >/dev/null 2>&1 || fail "$tool is not installed (use the PostgreSQL client of the server's major version or newer)"
  done
}

# use_url splits postgres://user:password@host/db into PGURL without the
# password and PGPASSWORD, because arguments are visible to every user of the
# host (ps) and the environment is not.
use_url() {
  local rest authority password
  case $1 in
    postgres://* | postgresql://*) ;;
    *) fail "the database URL must start with postgres://" ;;
  esac
  PGURL=$1
  rest=${1#*://}
  authority=${rest%%/*}
  if [[ $authority == *:*@* ]]; then
    password=${authority%@*}
    password=${password#*:}
    PGURL="${1%%://*}://${authority%%:*}@${authority##*@}${rest#"$authority"}"
    # %41 -> A
    password=${password//\\/\\\\}
    PGPASSWORD=$(printf '%b' "${password//%/\\x}")
    export PGPASSWORD
  fi
}

sql() { psql -X -v ON_ERROR_STOP=1 -At -d "$PGURL" "$@"; }

# user_tables is the FROM clause of all tables that hold data of ours.
# shellcheck disable=SC2034
user_tables="pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind = 'r' AND n.nspname NOT LIKE 'pg\\_%' AND n.nspname <> 'information_schema'"

# count_rows is SQL that prints schema.table<TAB>rows for every table (psql).
# shellcheck disable=SC2034
count_rows="SELECT format('SELECT %L, count(*) FROM %I.%I', n.nspname || '.' || c.relname, n.nspname, c.relname)
  FROM $user_tables ORDER BY n.nspname, c.relname \\gexec"

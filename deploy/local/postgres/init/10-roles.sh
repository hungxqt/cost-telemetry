#!/bin/sh
# Creates the roles used locally, mirroring production:
#   ct_owner  - owns the schema, runs migrations (non-superuser, CREATEROLE)
#   ct_app_rw - group role granted DML by migrations
#   ct_app    - application login, member of ct_app_rw
set -eu

: "${CT_LOCAL_DB_OWNER_PASSWORD:?set CT_LOCAL_DB_OWNER_PASSWORD in .env}"
: "${CT_LOCAL_DB_APP_PASSWORD:?set CT_LOCAL_DB_APP_PASSWORD in .env}"

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v owner_password="$CT_LOCAL_DB_OWNER_PASSWORD" \
  -v app_password="$CT_LOCAL_DB_APP_PASSWORD" \
  -v dbname="$POSTGRES_DB" <<'SQL'
CREATE ROLE ct_owner LOGIN CREATEROLE PASSWORD :'owner_password';
CREATE ROLE ct_app_rw NOLOGIN;
CREATE ROLE ct_app LOGIN PASSWORD :'app_password' IN ROLE ct_app_rw;
ALTER DATABASE :"dbname" OWNER TO ct_owner;
ALTER SCHEMA public OWNER TO ct_owner;
SQL

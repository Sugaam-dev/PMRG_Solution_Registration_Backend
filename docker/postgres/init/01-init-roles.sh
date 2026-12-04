#!/bin/sh
set -eu

# Bootstrap least-privilege roles and private pmrg schema for local development.
# This script runs only on fresh PostgreSQL volume initialization as POSTGRES_USER.

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" <<-EOSQL
    DO \$\$
    BEGIN
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_migrator') THEN
            CREATE ROLE pmrg_migrator WITH LOGIN PASSWORD '${PMRG_MIGRATOR_PASSWORD}' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'pmrg_app') THEN
            CREATE ROLE pmrg_app WITH LOGIN PASSWORD '${PMRG_APP_PASSWORD}' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
        END IF;
    END
    \$\$;

    -- Ensure migrator can create/own objects in the database's pmrg schema,
    -- while revoking public schema creation from PUBLIC.
    REVOKE CREATE ON SCHEMA public FROM PUBLIC;

    CREATE SCHEMA IF NOT EXISTS pmrg AUTHORIZATION pmrg_migrator;
    REVOKE ALL ON SCHEMA pmrg FROM PUBLIC;
    GRANT USAGE, CREATE ON SCHEMA pmrg TO pmrg_migrator;
    GRANT USAGE ON SCHEMA pmrg TO pmrg_app;

    -- Lock down default search_path for pmrg_app and pmrg_migrator.
    ALTER ROLE pmrg_migrator SET search_path = pmrg, public;
    ALTER ROLE pmrg_app SET search_path = pmrg;
EOSQL

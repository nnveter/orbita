-- The official PostgreSQL image runs this once on a new data volume.
-- Main owns its database and has no cluster administration privileges.
\getenv app_password ORBITA_PG_PASSWORD
CREATE ROLE orbita LOGIN PASSWORD :'app_password';
CREATE DATABASE orbita OWNER orbita;

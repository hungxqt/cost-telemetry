# syntax=docker/dockerfile:1
# Local PostgreSQL for Docker Compose. The init script is baked into the image
# instead of bind-mounted, so it also works when Docker Desktop does not share
# the repository folder. The script is executable so that the entrypoint runs
# it in its own shell instead of sourcing it. The server runs as the
# unprivileged postgres user; the named volume inherits its ownership.
FROM pgvector/pgvector:pg18
COPY --chmod=0755 init/ /docker-entrypoint-initdb.d/
USER postgres

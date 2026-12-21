#!/usr/bin/env bash
# The caller opens the database tunnel. Restore into an isolated, disposable database
# with the same dictionary files before publishing the encrypted artifact.
set -euo pipefail
umask 077
: "${PGPASSWORD:?}" "${PGUSER:?}" "${PGDATABASE:?}" "${BACKUP_RECIPIENT:?}"
out=${1:?output path required}
image=${BACKUP_IMAGE:-kharoborathus-db:latest}
tmp=$(mktemp -d)
container=
cleanup() {
  if [[ -n $container ]]; then docker rm -fv "$container" >/dev/null; fi
  rm -f "$tmp/snapshot"
  rmdir "$tmp"
}
trap cleanup EXIT
docker run --rm --network host -e PGUSER -e PGPASSWORD -e PGDATABASE "$image" \
  pg_dump -h 127.0.0.1 -p "${PGPORT:-5432}" --no-owner --no-acl --format=custom >"$tmp/snapshot"
container=$(docker run --rm -d --network none -e POSTGRES_HOST_AUTH_METHOD=trust "$image")
for i in {1..60}; do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
  sleep 1
done
docker exec -i "$container" pg_restore --exit-on-error --no-owner --no-acl -U postgres -d postgres <"$tmp/snapshot"
if [[ -n ${REHEARSAL_BINARY:-} ]]; then
  docker cp "$REHEARSAL_BINARY" "$container:/tmp/rehearsal"
  docker exec -e "POSTGRES_CONNECTION_STRING=postgresql://postgres@127.0.0.1/postgres?sslmode=disable" "$container" /tmp/rehearsal migrate
fi
docker exec "$container" psql -X -v ON_ERROR_STOP=1 -U postgres -c 'SELECT version FROM public.schema_version' -c 'SELECT count(*) AS articles FROM public.raw_posts'
age -r "$BACKUP_RECIPIENT" -o "$out" "$tmp/snapshot"
test -s "$out"

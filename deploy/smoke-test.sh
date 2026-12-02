#!/usr/bin/env bash
# Smoke test for the JNexus container image.
#
# Boots the real image against a throwaway PostgreSQL on a private docker
# network and checks what a scratch runtime (no shell, no OS packages, an
# unprivileged user) can break:
#
#   - the image really has no shell and reports the baked-in version
#   - -init completes without a database; secrets are generated once and are
#     owned by the runtime user with owner-only permissions
#   - the server boots as uid 10001 and honours TZ (embedded zone database)
#   - secrets survive restarts; a data volume written by the old shell
#     entrypoint is reused as is
#   - outbound HTTPS through the OS trust roots, DNS by container name
#   - custom CA trust from a /cacerts mount and from JNEXUS_TRUST_CA_URL,
#     with the control that the same certificate is rejected without them
#   - ping monitors (pure-Go ICMP over unprivileged sockets, started with the
#     net.ipv4.ping_group_range the compose files set: the image carries no ping
#     binary and its user has no NET_RAW)
#   - a 40 MB upload (multipart spill into TMPDIR, writable uploads volume)
#
# Usage: deploy/smoke-test.sh <image> [expected-version]
#   e.g. deploy/smoke-test.sh hmilyzhang/jnexus:2.113 2.113
#
# Requirements: docker, curl, python (3), openssl. Outbound access is used for one
# HTTPS probe of a public site (SMOKE_PUBLIC_HTTPS, default https://github.com)
# and for pulling postgres:16-alpine, alpine:3.22 and node:20-alpine.
# Everything it creates is removed on exit; it stops at the first failure.

set -euo pipefail

IMAGE="${1:?usage: smoke-test.sh <image> [expected-version]}"
EXPECT_VERSION="${2:-}"
APP_PORT="${SMOKE_APP_PORT:-18080}"
LEGACY_PORT="${SMOKE_LEGACY_PORT:-18081}"
PUBLIC_HTTPS="${SMOKE_PUBLIC_HTTPS:-https://github.com}"

NET=jnexus-smoke-net
PG=jnexus-smoke-pg
TLS=jnexus-smoke-tls
APP=jnexus-smoke-app
LEGACY=jnexus-smoke-legacy
VOL_INIT=jnexus-smoke-init
VOL_DATA=jnexus-smoke-data
VOL_UPLOADS=jnexus-smoke-uploads
VOL_LEGACY=jnexus-smoke-legacy

WORK="$(mktemp -d)"
case "$(uname -s)" in
  MINGW*|MSYS*)
    # Git Bash: docker.exe wants Windows paths and must not have its arguments rewritten
    WORK="$(cygpath -w "$WORK")"
    export MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*'
    ;;
esac

cleanup() {
  docker rm -f "$APP" "$LEGACY" "$TLS" "$PG" >/dev/null 2>&1 || true
  docker volume rm "$VOL_INIT" "$VOL_DATA" "$VOL_UPLOADS" "$VOL_LEGACY" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

fail() {
  echo "SMOKE FAIL: $*" >&2
  for c in "$APP" "$LEGACY"; do
    # --type: a volume of the same name exists and would make inspect succeed
    if docker inspect --type container "$c" >/dev/null 2>&1; then
      echo "--- last 30 log lines of $c ---" >&2
      docker logs --tail 30 "$c" >&2 || true
    fi
  done
  exit 1
}

# python 3: python3 first, but only one that really runs - Windows ships a
# "python3" alias that only prints a hint to install Python from the Store
PYTHON=""
for candidate in python3 python; do
  if command -v "$candidate" >/dev/null 2>&1 \
    && "$candidate" -c 'import sys; sys.exit(sys.version_info[0] < 3)' >/dev/null 2>&1; then
    PYTHON="$(command -v "$candidate")"
    break
  fi
done
[ -n "$PYTHON" ] || fail "python 3 is required (python3 or python on PATH)"

# json <key>...: prints one value of the JSON object on stdin
json() {
  "$PYTHON" -c '
import sys, json
v = json.load(sys.stdin)
for k in sys.argv[1:]:
    v = v[k]
print(str(v).lower() if isinstance(v, bool) else v)' "$@"
}

# run_app <name> <host-port> <data-volume> [extra docker args...]
# The sysctl mirrors deploy/docker-compose.yml: a container's network namespace
# starts with ping_group_range "1 0", which denies unprivileged ICMP sockets.
run_app() {
  local name="$1" port="$2" volume="$3"
  shift 3
  docker run -d --name "$name" --network "$NET" -p "$port:8080" \
    --sysctl 'net.ipv4.ping_group_range=0 2147483647' \
    -e TZ=Asia/Shanghai \
    -e JNEXUS_DB_HOST="$PG" -e JNEXUS_DB_USER=jnexus \
    -e JNEXUS_DB_PASSWORD=jnexus123 -e JNEXUS_DB_NAME=jnexus \
    -v "$volume:/app/data" "$@" "$IMAGE" >/dev/null
}

# wait_ready <container> <base-url>
wait_ready() {
  local name="$1" url="$2" i
  for i in $(seq 1 60); do
    if curl -fsS -o /dev/null --max-time 5 "$url/api/system/info" 2>/dev/null; then
      return 0
    fi
    if [ "$(docker inspect --type container -f '{{.State.Running}}' "$name")" != "true" ]; then
      fail "$name exited during start-up"
    fi
    sleep 2
  done
  fail "$name did not become ready within 120 seconds"
}

volume_sha() {  # <volume> <file>
  docker run --rm -v "$1:/data:ro" alpine:3.22 sha256sum "/data/$2" | cut -d' ' -f1
}

legacy_sha() {
  docker run --rm -v "$VOL_LEGACY:/data:ro" alpine:3.22 \
    sh -c 'cd /data && cat aes_key jwt_secret gw_secret | sha256sum' | cut -d' ' -f1
}

login() {  # <base-url>
  TOKEN="$(curl -sS -X POST "$1/api/login" -H 'Content-Type: application/json' \
    -d '{"username":"admin","password":"admin123"}' | json token)" || true
  [ -n "${TOKEN:-}" ] || fail "admin login failed against $1"
}

new_monitor() {  # <json-definition> -> id
  curl -sS -X POST "$BASE/api/monitors" -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d "$1" | json id
}

probe_up() {  # <monitor-id> -> true | false
  curl -sS -X POST "$BASE/api/monitors/$1/test" -H "Authorization: Bearer $TOKEN" | json up
}

probe_error() {  # <monitor-id>
  curl -sS -X POST "$BASE/api/monitors/$1/test" -H "Authorization: Bearer $TOKEN" | json error
}

echo "[1/6] image sanity"
# The failure reason matters: an unreachable daemon fails this command too.
sh_err="$(docker run --rm --entrypoint /bin/sh "$IMAGE" -c 'true' 2>&1)" \
  && fail "the image still contains /bin/sh (expected a scratch runtime)"
case "$sh_err" in
  *"/bin/sh"*"no such file or directory"*) ;;  # the shell is missing: expected
  *) fail "could not confirm that the image has no shell: $sh_err" ;;
esac
if [ -n "$EXPECT_VERSION" ]; then
  got="$(docker run --rm "$IMAGE" -version)" || fail "could not read the image version: $got"
  [ "$got" = "$EXPECT_VERSION" ] || fail "image reports version '$got', expected '$EXPECT_VERSION'"
fi

echo "[2/6] -init on a fresh volume, without a database"
docker volume create "$VOL_INIT" >/dev/null
# the container is --rm, so its output only survives in init_out
init_out="$(docker run --rm -e JNEXUS_ENTRYPOINT_TEST=1 -v "$VOL_INIT:/app/data" "$IMAGE" 2>&1)" \
  || fail "init-only run failed: $init_out"
echo "$init_out" | grep -q "TEST mode: setup complete" || fail "init-only run did not complete: $init_out"
for line in "已生成AES 主密钥" "已生成JWT 密钥" "已生成RDP 网关密钥" "CA bundle merged"; do
  echo "$init_out" | grep -q "$line" || fail "init log is missing '$line': $init_out"
done
VOL_CHECK="$(cat <<'SH'
set -e
for f in aes_key jwt_secret gw_secret ca-bundle.crt; do
  [ -f "/data/$f" ] || { echo "$f was not created"; exit 1; }
  [ "$(stat -c "%u:%g" "/data/$f")" = "10001:10001" ] || { echo "unexpected owner on $f"; exit 1; }
done
for f in aes_key jwt_secret gw_secret; do
  [ "$(stat -c "%a" "/data/$f")" = "600" ] || { echo "unexpected mode on $f"; exit 1; }
done
[ "$(head -n 1 /data/aes_key | base64 -d | wc -c)" = "32" ] || { echo "aes_key is not a 32-byte key"; exit 1; }
[ "$(tr -d "\n" < /data/gw_secret | wc -c)" = "32" ] || { echo "gw_secret is not 32 characters"; exit 1; }
grep -q "BEGIN CERTIFICATE" /data/ca-bundle.crt || { echo "CA bundle holds no certificate"; exit 1; }
[ -z "$(ls /data/*.tmp 2>/dev/null)" ] || { echo "temporary files left behind"; exit 1; }
SH
)"
docker run --rm -v "$VOL_INIT:/data:ro" alpine:3.22 sh -c "$VOL_CHECK" \
  || fail "secrets on the init volume are not as expected"

echo "[3/6] boot against PostgreSQL"
docker network create "$NET" >/dev/null
docker volume create "$VOL_DATA" >/dev/null
docker volume create "$VOL_UPLOADS" >/dev/null
docker volume create "$VOL_LEGACY" >/dev/null
docker run -d --name "$PG" --network "$NET" \
  -e POSTGRES_USER=jnexus -e POSTGRES_PASSWORD=jnexus123 -e POSTGRES_DB=jnexus \
  postgres:16-alpine >/dev/null
for i in $(seq 1 60); do
  # TCP only: the image starts a socket-only server first while it initialises
  docker exec "$PG" pg_isready -h 127.0.0.1 -U jnexus -d jnexus >/dev/null 2>&1 && break
  [ "$i" = 60 ] && fail "postgres did not become ready"
  sleep 2
done

# self-signed certificate that is its own CA, served over HTTPS (the target)
# and over HTTP (for the JNEXUS_TRUST_CA_URL path)
mkdir -p "$WORK/tls" "$WORK/cacerts"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$WORK/tls/key.pem" -out "$WORK/tls/ca.crt" \
  -days 2 -subj "/CN=$TLS" -addext "subjectAltName=DNS:$TLS" >/dev/null 2>&1
cp "$WORK/tls/ca.crt" "$WORK/cacerts/internal-ca.crt"
TLS_SERVER="$(cat <<'JS'
const fs = require("fs"), https = require("https"), http = require("http");
const cert = fs.readFileSync("/c/ca.crt"), key = fs.readFileSync("/c/key.pem");
https.createServer({ cert, key }, (q, s) => { s.writeHead(200); s.end("ok"); }).listen(8443);
http.createServer((q, s) => {
  if (q.url === "/ca.crt") { s.writeHead(200, { "Content-Type": "text/plain" }); s.end(cert); }
  else { s.writeHead(404); s.end(); }
}).listen(8080);
JS
)"
docker run -d --name "$TLS" --network "$NET" -v "$WORK/tls:/c:ro" node:20-alpine \
  node -e "$TLS_SERVER" >/dev/null

BASE="http://127.0.0.1:$APP_PORT"
run_app "$APP" "$APP_PORT" "$VOL_DATA" -v "$VOL_UPLOADS:/app/uploads"
wait_ready "$APP" "$BASE"

# docker top matches the container's processes through the PID column, so that
# column has to be requested; the UID column is looked up in the header so the
# column order does not matter.
top_out="$(docker top "$APP" -eo pid,uid)" || fail "could not list the server process: $top_out"
uids="$(printf '%s\n' "$top_out" \
  | awk 'NR == 1 { for (i = 1; i <= NF; i++) if ($i == "UID") col = i; next } col && NF >= col { print $col }' \
  | sort -u | tr -d '[:space:]')"
[ "$uids" = "10001" ] || fail "the server does not run as uid 10001 (uid(s): '$uids'):
$top_out"

# The logs are read once per container start: with pipefail, piping docker logs
# into grep -q or head can fail on the closed pipe once they stop reading early.
app_logs="$(docker logs "$APP" 2>&1)"
"$PYTHON" - "$(head -n 1 <<< "$app_logs")" <<'PY' || fail "TZ=Asia/Shanghai is not honoured in the log timestamps (first line: $(head -n 1 <<< "$app_logs"))"
import sys, re, datetime
m = re.match(r"\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}", sys.argv[1])
if not m:
    sys.exit("first log line carries no timestamp: %r" % sys.argv[1])
logged = datetime.datetime.strptime(m.group(0), "%Y/%m/%d %H:%M:%S")
shanghai = datetime.timezone(datetime.timedelta(hours=8))
now = datetime.datetime.now(shanghai).replace(tzinfo=None)
if abs((logged - now).total_seconds()) > 900:
    sys.exit("log time %s is not Asia/Shanghai time (about %s now)" % (logged, now))
PY
grep -q "已生成AES 主密钥" <<< "$app_logs" || fail "first start did not generate the master key: $app_logs"
key1="$(volume_sha "$VOL_DATA" aes_key)"

login "$BASE"
curl -fsS -o /dev/null "$BASE/" || fail "the frontend is not served"

echo "[4/6] runtime checks: outbound HTTPS, DNS, custom CA, ping, upload"
M_PUB="$(new_monitor "{\"name\":\"smoke-public-https\",\"type\":\"http\",\"target\":\"$PUBLIC_HTTPS\",\"method\":\"GET\",\"timeout_sec\":15,\"enabled\":false}")"
[ -n "$M_PUB" ] || fail "could not create the public HTTPS monitor"
up=false
for i in 1 2 3; do
  up="$(probe_up "$M_PUB")"
  [ "$up" = "true" ] && break
  sleep 3
done
[ "$up" = "true" ] || fail "HTTPS probe of $PUBLIC_HTTPS failed (OS trust roots): $(probe_error "$M_PUB")"

M_PING="$(new_monitor "{\"name\":\"smoke-ping\",\"type\":\"ping\",\"target\":\"$PG\",\"timeout_sec\":5,\"enabled\":false}")"
[ "$(probe_up "$M_PING")" = "true" ] \
  || fail "ping monitor against $PG failed (pure-Go ICMP): $(probe_error "$M_PING")"

head -c 40000000 /dev/urandom > "$WORK/big.bin"
upload="$(curl -sS -X POST "$BASE/api/files/upload" -H "Authorization: Bearer $TOKEN" -F "file=@$WORK/big.bin")"
echo "$upload" | grep -q '"size":40000000' || fail "40 MB upload failed: $upload"

M_TLS="$(new_monitor "{\"name\":\"smoke-custom-ca\",\"type\":\"http\",\"target\":\"https://$TLS:8443/\",\"timeout_sec\":10,\"enabled\":false}")"
# control: the self-signed certificate must not be trusted before the CA is provided
[ "$(probe_up "$M_TLS")" = "false" ] || fail "the self-signed certificate is trusted without its CA"
err="$(probe_error "$M_TLS")"
echo "$err" | grep -qiE "x509|certificate" || fail "custom-CA control failed for another reason: $err"

echo "[5/6] restarts: secrets persist; CA from the /cacerts mount, then from JNEXUS_TRUST_CA_URL"
docker rm -f "$APP" >/dev/null
sleep 1
run_app "$APP" "$APP_PORT" "$VOL_DATA" -v "$VOL_UPLOADS:/app/uploads" -v "$WORK/cacerts:/cacerts:ro"
wait_ready "$APP" "$BASE"
app_logs="$(docker logs "$APP" 2>&1)"
grep -q "已生成" <<< "$app_logs" && fail "restart generated a new secret"
[ "$(volume_sha "$VOL_DATA" aes_key)" = "$key1" ] || fail "master key changed across a restart"
login "$BASE"
grep -q "CA bundle merged" <<< "$app_logs" || fail "the mounted CA was not merged: $app_logs"
[ "$(probe_up "$M_TLS")" = "true" ] \
  || fail "custom CA from the /cacerts mount is not trusted: $(probe_error "$M_TLS")"

docker rm -f "$APP" >/dev/null
sleep 1
run_app "$APP" "$APP_PORT" "$VOL_DATA" -v "$VOL_UPLOADS:/app/uploads" -e "JNEXUS_TRUST_CA_URL=http://$TLS:8080/ca.crt"
wait_ready "$APP" "$BASE"
app_logs="$(docker logs "$APP" 2>&1)"
grep -q "已生成" <<< "$app_logs" && fail "restart generated a new secret"
[ "$(volume_sha "$VOL_DATA" aes_key)" = "$key1" ] || fail "master key changed across a restart"
grep -qF "已从 http://$TLS:8080/ca.crt 获取内部 CA 证书" <<< "$app_logs" \
  || fail "the CA certificate was not fetched through JNEXUS_TRUST_CA_URL: $app_logs"
login "$BASE"
[ "$(probe_up "$M_TLS")" = "true" ] \
  || fail "custom CA from JNEXUS_TRUST_CA_URL is not trusted: $(probe_error "$M_TLS")"

echo "[6/6] upgrade path: a data volume written by the old shell entrypoint"
# exactly what deploy/entrypoint.sh (2.112 and earlier) left behind: generated
# values end with a newline, and the container ran as uid 10001 owning the data
# directory with every secret chmod'ed 600
LEGACY_KEY="$("$PYTHON" -c 'import base64; print(base64.b64encode(bytes(32)).decode())')"
docker run --rm -v "$VOL_LEGACY:/data" -e LEGACY_KEY="$LEGACY_KEY" alpine:3.22 sh -c '
  umask 077
  printf "%s\n" "$LEGACY_KEY" > /data/aes_key
  head -c 48 /dev/urandom | base64 > /data/jwt_secret
  head -c 24 /dev/urandom | base64 > /data/gw_secret
  chown 10001:10001 /data /data/aes_key /data/jwt_secret /data/gw_secret
  chmod 600 /data/aes_key /data/jwt_secret /data/gw_secret
'
legacy_before="$(legacy_sha)"
LEGACY_BASE="http://127.0.0.1:$LEGACY_PORT"
run_app "$LEGACY" "$LEGACY_PORT" "$VOL_LEGACY"
wait_ready "$LEGACY" "$LEGACY_BASE"
legacy_logs="$(docker logs "$LEGACY" 2>&1)"
grep -q "已生成" <<< "$legacy_logs" && fail "a volume written by the old entrypoint was not reused"
[ "$(legacy_sha)" = "$legacy_before" ] || fail "files written by the old entrypoint were modified"
login "$LEGACY_BASE"

echo "SMOKE OK: $IMAGE passed all checks"

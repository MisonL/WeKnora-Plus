#!/usr/bin/env bash
# Upload admission soak for staging.
#
# Drives concurrent uploads through the knowledge upload endpoint and reports
# the status distribution plus latency percentiles, so the admission gate
# (UPLOAD_MAX_CONCURRENCY / UPLOAD_MAX_INFLIGHT_BYTES / per-tenant and per-IP
# caps) can be observed under load instead of only reasoned about.
#
# Every request carries unique content (a unique name plus a per-request
# nonce appended to the fixture), so the server performs a full store-and-parse
# instead of short-circuiting on the content-hash duplicate check.
# Each request therefore leaves a document and a parse job behind: run this
# against staging at low load and clean up the soak documents afterwards.
#
# Usage:
#   scripts/soak-upload.sh --base-url http://staging:8080 --token "$JWT" \
#     --kb <knowledge-base-id> --file ./fixture.md \
#     [--requests 20] [--concurrency 4] [--prefix soak] [--yes]
#
# Exit status: 0 when every request reached the server (429 refusals are a
# valid admission outcome), 1 when any request failed at the transport level
# or the server answered 5xx.
set -u

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

BASE_URL=""
TOKEN=""
KB=""
FILE=""
REQUESTS=20
CONCURRENCY=4
PREFIX="soak"
CONFIRM=""

while [ $# -gt 0 ]; do
  case "$1" in
    --base-url) BASE_URL="$2"; shift 2 ;;
    --token) TOKEN="$2"; shift 2 ;;
    --kb) KB="$2"; shift 2 ;;
    --file) FILE="$2"; shift 2 ;;
    --requests) REQUESTS="$2"; shift 2 ;;
    --concurrency) CONCURRENCY="$2"; shift 2 ;;
    --prefix) PREFIX="$2"; shift 2 ;;
    --yes) CONFIRM=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ -z "$BASE_URL" ] || [ -z "$TOKEN" ] || [ -z "$KB" ] || [ -z "$FILE" ]; then
  echo "--base-url, --token, --kb and --file are required" >&2
  usage >&2
  exit 2
fi
if [ ! -f "$FILE" ]; then
  echo "fixture file not found: $FILE" >&2
  exit 2
fi
case "$BASE_URL" in
  http://*|https://*) ;;
  *) echo "--base-url must start with http:// or https://" >&2; exit 2 ;;
esac
case "$REQUESTS$CONCURRENCY" in
  *[!0-9]*|"") echo "--requests and --concurrency must be positive integers" >&2; exit 2 ;;
esac
if [ "$REQUESTS" -lt 1 ] || [ "$CONCURRENCY" -lt 1 ]; then
  echo "--requests and --concurrency must be positive integers" >&2
  exit 2
fi

HOST=$(printf '%s' "$BASE_URL" | sed -E 's#^https?://##; s#/.*$##')
case "$HOST" in
  localhost*|127.0.0.1*|\[::1\]*) ;;
  *)
    if [ -z "$CONFIRM" ]; then
      echo "refusing to load non-local host '$HOST' without --yes (staging only, low load)" >&2
      exit 2
    fi
    ;;
esac

TMPDIR_SOAK=$(mktemp -d "${TMPDIR:-/tmp}/upload-soak.XXXXXX") || exit 1
trap 'rm -rf "$TMPDIR_SOAK"' EXIT INT TERM

# Derive the upload name's extension from the fixture: the server validates
# the type by file name, so a hardcoded .bin makes every request a 400 and
# the soak measures validation instead of admission.
EXT="bin"
case "$FILE" in
  *.*) EXT="${FILE##*.}" ;;
esac

SIZE=$(wc -c < "$FILE" | tr -d ' ')
echo "upload soak: url=$BASE_URL kb=$KB file=$(basename "$FILE") (${SIZE} bytes)"
echo "  requests=$REQUESTS concurrency=$CONCURRENCY prefix=$PREFIX"
echo "  every request stores a new document and leaves a parse job; clean up afterwards"

run_one() {
  i="$1"
  name="${PREFIX}-$(date +%s)-${i}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n').${EXT}"
  hdr="$TMPDIR_SOAK/h.$i"
  code=""
  time=""
  # The server deduplicates by content hash, so a shared fixture would answer
  # 409 after the first store; append a nonce so every request is a real
  # store-and-parse.
  cp "$FILE" "$TMPDIR_SOAK/f.$i"
  printf '\nsoak request %s %s\n' "$i" "$name" >> "$TMPDIR_SOAK/f.$i"
  read_line=$(curl -sS --max-time 300 -D "$hdr" -o /dev/null \
    -w '%{http_code} %{time_total}' \
    -H "Authorization: Bearer $TOKEN" \
    -F "file=@$TMPDIR_SOAK/f.$i;filename=${name}" \
    -F "fileName=${name}" \
    "${BASE_URL%/}/api/v1/knowledge-bases/${KB}/knowledge/file" 2>"$TMPDIR_SOAK/e.$i")
  status=$?
  if [ "$status" -ne 0 ]; then
    printf '000 0 transport\n' >> "$TMPDIR_SOAK/results"
    return
  fi
  code=${read_line% *}
  time=${read_line#* }
  retry="-"
  if [ "$code" = "429" ]; then
    retry=$(awk 'tolower($1)=="retry-after:"{print $2; exit}' "$hdr" | tr -d '\r')
    [ -n "$retry" ] || retry="none"
  fi
  printf '%s %s %s\n' "$code" "$time" "$retry" >> "$TMPDIR_SOAK/results"
}

export -f run_one
export TMPDIR_SOAK BASE_URL TOKEN KB FILE PREFIX EXT

seq 1 "$REQUESTS" | xargs -P "$CONCURRENCY" -I{} bash -c 'run_one {}'

RESULTS="$TMPDIR_SOAK/results"
if [ ! -f "$RESULTS" ]; then
  echo "no results recorded" >&2
  exit 1
fi

TOTAL=$(wc -l < "$RESULTS" | tr -d ' ')
echo
echo "status distribution (code count):"
awk '{c[$1]++} END {for (k in c) printf "  %s %d\n", k, c[k]}' "$RESULTS" | sort

awk '$1==429 {print $3}' "$RESULTS" | sort | uniq -c | while read -r n retry; do
  echo "429 Retry-After=$retry: $n"
done

awk '{print $2}' "$RESULTS" | sort -n > "$TMPDIR_SOAK/times"
P50=$(( (TOTAL + 1) / 2 ))
P95=$(( (TOTAL * 95 + 99) / 100 ))
[ "$P95" -lt 1 ] && P95=1
T50=$(sed -n "${P50}p" "$TMPDIR_SOAK/times")
T95=$(sed -n "${P95}p" "$TMPDIR_SOAK/times")
echo "latency: p50=${T50}s p95=${T95}s (n=$TOTAL)"

FAILED=$(awk '$1=="000" || $1 ~ /^5/ {n++} END {print n+0}' "$RESULTS")
echo "transport/5xx failures: $FAILED"
if [ "$FAILED" -gt 0 ]; then
  exit 1
fi

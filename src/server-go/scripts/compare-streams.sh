#!/usr/bin/env bash
# Compares the stream lists of the TS and Go servers.
#
# Usage: compare-streams.sh <ts-base-url> <go-base-url> <token> <type:id>...
#   e.g. compare-streams.sh http://localhost:3000 http://localhost:3001 TOKEN \
#          movie:tt1375666 series:tt0903747:1:2
#
# Prints "OK <id>" per match or a unified diff; exits 1 on any difference or
# HTTP error. Needs curl and python3.
set -u

if [ "$#" -lt 4 ]; then
  echo "usage: $0 <ts-base-url> <go-base-url> <token> <type:id>..." >&2
  exit 2
fi

ts=${1%/}
go=${2%/}
token=$3
shift 3

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# normalize reads a stream list on stdin and prints it with a placeholder for
# the scheme and host of every stream url, in a stable layout.
normalize() {
  python3 -I -c '
import json, re, sys
data = json.load(sys.stdin)
for s in data.get("streams", []):
    if isinstance(s.get("url"), str):
        s["url"] = re.sub(r"^[a-zA-Z][a-zA-Z0-9+.-]*://[^/]*", "http://HOST", s["url"])
print(json.dumps(data, sort_keys=True, indent=2, ensure_ascii=False))
'
}

# fetch <base> <path> <outfile>: normalized body, or an error on stderr.
fetch() {
  local base=$1 path=$2 out=$3 code
  code=$(curl -sS -o "$out.raw" -w '%{http_code}' "$base$path") || return 1
  if [ "$code" != 200 ]; then
    echo "HTTP $code from $base$path" >&2
    return 1
  fi
  normalize <"$out.raw" >"$out" || {
    echo "invalid JSON from $base$path" >&2
    return 1
  }
}

status=0
for arg in "$@"; do
  type=${arg%%:*}
  id=${arg#*:}
  if [ "$type" = "$arg" ] || [ -z "$id" ]; then
    echo "bad argument '$arg', expected type:id" >&2
    status=1
    continue
  fi
  path="/api/auth/$token/stream/$type/${id//:/%3A}.json"
  if ! fetch "$ts" "$path" "$tmp/ts.json" || ! fetch "$go" "$path" "$tmp/go.json"; then
    echo "ERROR $arg"
    status=1
    continue
  fi
  if diff -u --label "ts $arg" --label "go $arg" "$tmp/ts.json" "$tmp/go.json"; then
    echo "OK $arg"
  else
    status=1
  fi
done
exit "$status"

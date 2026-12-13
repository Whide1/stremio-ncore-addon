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
# the scheme and host of every stream url, in a stable layout. The user token
# is replaced by *** in every string, so diffs never show it.
normalize() {
  python3 -I -c '
import json, re, sys
token = sys.argv[1]
def scrub(v):
    if isinstance(v, str):
        return v.replace(token, "***") if token else v
    if isinstance(v, list):
        return [scrub(x) for x in v]
    if isinstance(v, dict):
        return {scrub(k): scrub(x) for k, x in v.items()}
    return v
data = json.load(sys.stdin)
for s in data.get("streams", []):
    if isinstance(s.get("url"), str):
        s["url"] = re.sub(r"^[a-zA-Z][a-zA-Z0-9+.-]*://[^/]*", "http://HOST", s["url"])
print(json.dumps(scrub(data), sort_keys=True, indent=2, ensure_ascii=False))
' "$token"
}

# redact replaces every occurrence of the token on stdin with ***.
redact() {
  python3 -I -c '
import sys
t = sys.argv[1]
data = sys.stdin.read()
sys.stdout.write(data.replace(t, "***") if t else data)
' "$token"
}

# fetch <base> <path> <display-path> <outfile>: normalized body, or an error on
# stderr. Only the display path (token redacted) is ever printed.
fetch() {
  local base=$1 path=$2 shown=$3 out=$4 code
  # The URL goes in on stdin so the token never shows up in the process list.
  if ! code=$(printf 'url = "%s%s"\n' "$base" "$path" | curl -sS -K - -o "$out.raw" -w '%{http_code}' 2>"$out.err"); then
    redact <"$out.err" >&2
    echo "request failed: $base$shown" >&2
    return 1
  fi
  if [ "$code" != 200 ]; then
    echo "HTTP $code from $base$shown" >&2
    return 1
  fi
  normalize <"$out.raw" >"$out" || {
    echo "invalid JSON from $base$shown" >&2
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
  shown="/api/auth/***/stream/$type/${id//:/%3A}.json"
  if ! fetch "$ts" "$path" "$shown" "$tmp/ts.json" || ! fetch "$go" "$path" "$shown" "$tmp/go.json"; then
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

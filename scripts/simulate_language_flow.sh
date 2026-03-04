#!/usr/bin/env bash
set -euo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
PHONE="${PHONE:-+37400000000}"

json_escape() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/\"/\\"/g'
}

post_text() {
  local text="$1"
  local payload
  payload=$(printf '{"text":"%s"}' "$(json_escape "$text")")
  curl -s -X POST "${BASE_URL}/api/text" \
    -H "Content-Type: application/json" \
    -H "X-User-Phone: ${PHONE}" \
    -d "${payload}"
}

echo "1) Start a taxi request (requires maps configured)"
post_text "call taxi from home to cascade"
printf "\n\n"

echo "2) Pick the first candidate"
post_text "1"
printf "\n\n"

echo "3) Ask a new question while taxi confirmation is pending"
post_text "change the home address"
printf "\n\n"

echo "4) Cancel the taxi request"
post_text "cancel it"
printf "\n"

#!/bin/bash

cd ~/taxi-ai-backend

# Load env file if present (without executing it)
if [ -f .env ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    case "$line" in
      ''|'#'*) continue ;;
    esac
    line="${line#export }"
    key="${line%%=*}"
    value="${line#*=}"
    if [ -z "$key" ] || [ "$key" = "$value" ]; then
      continue
    fi
    if [[ "$value" == \"*\" && "$value" == *\" ]]; then
      value="${value:1:-1}"
    elif [[ "$value" == \'*\' && "$value" == *\' ]]; then
      value="${value:1:-1}"
    fi
    printf -v "$key" '%s' "$value"
    export "$key"
  done < .env
fi

# Set defaults if not provided
export PORT="${PORT:-8080}"
export DATABASE_URL="${DATABASE_URL:-taxi_user:StrongPassword123!@tcp(localhost:3306)/taxi_ai?parseTime=true}"
export REDIS_URL="${REDIS_URL:-localhost:6379}"

# Build if needed
go build -o taxi-ai ./cmd/api

# Run
./taxi-ai

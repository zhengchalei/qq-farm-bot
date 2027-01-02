#!/usr/bin/env bash
# Prepares host directories and .env for a fresh server deployment before docker compose up.
# Safe to re-run: an existing .env is left untouched.
set -euo pipefail
cd "$(dirname "$0")/.."

mkdir -p data

if [[ ! -f .env ]]; then
  cp .env.example .env
  admin_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  # Replace the placeholder line so the console token is unique to this host.
  if sed --version >/dev/null 2>&1; then
    sed -i "s/^ADMIN_TOKEN=.*/ADMIN_TOKEN=${admin_token}/" .env
  else
    sed -i.bak "s/^ADMIN_TOKEN=.*/ADMIN_TOKEN=${admin_token}/" .env && rm -f .env.bak
  fi
  echo "[init] generated .env"
  echo "[init] ADMIN_TOKEN=${admin_token}"
else
  echo "[init] .env already exists, leaving it unchanged"
fi

chmod 600 .env 2>/dev/null || true
echo "[init] done. Next: docker compose up -d --build"

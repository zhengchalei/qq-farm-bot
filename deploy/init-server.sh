#!/usr/bin/env bash
# Prepares host directories and secrets for a fresh server deployment before docker compose up.
# Safe to re-run: existing .env and NapCat token files are left untouched.
set -euo pipefail
cd "$(dirname "$0")/.."

mkdir -p data/secrets data/napcat/config data/napcat/QQ

umask 077
if [[ ! -s data/secrets/napcat-token ]]; then
  od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > data/secrets/napcat-token
  echo "[init] generated data/secrets/napcat-token"
fi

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

chmod 600 data/secrets/napcat-token .env 2>/dev/null || true
echo "[init] done. Next: docker compose up -d --build"

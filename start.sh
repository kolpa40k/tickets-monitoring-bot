#!/bin/sh
set -eu
cd "$(dirname "$0")"
if [ ! -f .env ]; then
  (umask 077; cp .env.example .env)
  echo 'Fill in .env before starting.' >&2
  exit 1
fi
exec ./flightwatcher-linux-amd64

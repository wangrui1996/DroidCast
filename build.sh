#!/bin/sh
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
ARCH=${1:-amd64}
target=${2:-all}
case "$ARCH" in amd64|arm64) ;; *) echo 'Usage: build.sh [amd64|arm64] [all|native|linux|windows-amd64|image|publish] [bake options...]' >&2; exit 2;; esac
case "$target" in all|native|linux|image|publish) ;; windows-amd64) test "$ARCH" = amd64 || { echo 'Windows target requires amd64 build host' >&2; exit 2; };; *) echo "Unknown target: $target" >&2; exit 2;; esac
[ "$#" -eq 0 ] || shift
[ "$#" -eq 0 ] || shift
host=$(docker info --format '{{.Architecture}}')
case "$host" in x86_64|amd64) host=amd64;; aarch64|arm64) host=arm64;; esac
if [ "$host" != "$ARCH" ]; then echo "Docker host is $host; requested $ARCH. Use a matching native host." >&2; exit 1; fi
export ARCH
exec docker buildx bake -f docker-bake.hcl "$@" "$target"

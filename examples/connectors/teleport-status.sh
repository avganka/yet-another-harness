#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
    printf '%s\n' 'Provide the absolute Teleport profile directory' >&2
    exit 2
fi
case "$1" in
    /*) ;;
    *) printf '%s\n' 'Teleport profile directory must be absolute' >&2; exit 2 ;;
esac
if ! command -v tsh >/dev/null 2>&1; then
    printf '%s\n' 'Install tsh and make it available on PATH' >&2
    exit 2
fi

# This adapter has a fixed operation. Connector action arguments are not forwarded.
if status=$(TELEPORT_HOME="$1" tsh status --client --format=json </dev/null 2>&1); then
    printf '%s\n' "$status"
else
    case "$status" in
        *'Not logged in'*|*'No active profile'*|*'Active profile expired'*)
            printf '%s\n' 'AUTH_EXPIRED: sign in with tsh login in your terminal' >&2
            ;;
        *)
            printf '%s\n' 'tsh status failed; check the Teleport profile in your terminal' >&2
            ;;
    esac
    exit 1
fi

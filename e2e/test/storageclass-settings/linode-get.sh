#!/usr/bin/env bash
set -euo pipefail

curl_options=()
case "${1:-}" in
  space)
    projection='{"id": .id, "label": .label}'
    if [[ "$SPACE_ID" =~ ^[1-9][0-9]*$ && -z "$SPACE_LABEL" ]]; then
      path="nfs/spaces/$SPACE_ID"
    elif [[ -z "$SPACE_ID" && -n "$SPACE_LABEL" ]]; then
      path=nfs/spaces
      curl_options+=(--header "X-Filter: $SPACE_FILTER")
      projection="select(.results == 1 and (.data | length) == 1) | .data[0] | $projection"
    else
      printf 'E2E_STORAGE_CLASS must specify either a positive Space ID or an exact Space label\n' >&2
      exit 2
    fi
    ;;
  filesystem)
    if [[ ! "$VOLUME_HANDLE" =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]]; then
      printf 'volume handle must have format SPACE_ID/FILESYSTEM_ID\n' >&2
      exit 2
    fi
    path="nfs/spaces/${VOLUME_HANDLE%%/*}/filesystems/${VOLUME_HANDLE#*/}"
    projection='{"id": .id, "space_id": .space_id, "tags": .tags}'
    ;;
  *)
    printf 'usage: bash linode-get.sh {space|filesystem}\n' >&2
    exit 2
    ;;
esac

: "${LINODE_URL:?Set LINODE_URL to the HTTPS API base including its version path}"
: "${LINODE_TOKEN:?Set LINODE_TOKEN through the selected account environment}"
case "$LINODE_TOKEN" in
  *$'\r'*|*$'\n'*) printf 'LINODE_TOKEN must not contain line breaks\n' >&2; exit 2 ;;
esac
token=$LINODE_TOKEN
unset LINODE_TOKEN

if [[ -n "${LINODE_CA:-}" ]]; then
  curl_options+=(--cacert "$LINODE_CA")
fi

# Read the authorization header from stdin to keep the token out of curl's arguments.
printf 'Authorization: Bearer %s\n' "$token" |
  curl -q --fail --silent --show-error --proto '=https' \
    --connect-timeout 10 --max-time 15 --header @- \
    "${curl_options[@]}" "${LINODE_URL%/}/$path" |
  yq -p=json -o=json -e "$projection"

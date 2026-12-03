#!/bin/sh
set -e
export LC_ALL=C
dir="/data/chainsaw-rox/$1"
file="$dir/fixture"
delete_file="$dir/delete-fixture"
expected='read-only fixture'

deny() {
  operation=$1
  shift
  if output=$("$@" 2>&1); then
    printf 'Unexpectedly allowed %s\n' "$operation" >&2
    return 1
  fi
  case "$output" in
    *'Read-only file system'*) ;;
    *) printf '%s failed for the wrong reason: %s\n' "$operation" "$output" >&2; return 1 ;;
  esac
}

test "$(stat -c '%a' "$dir")" = 777
test "$(stat -c '%a' "$file")" = 666
printf '%s\n' "$expected" | cmp - "$file"
printf '%s\n' "$expected" | cmp - "$delete_file"
test ! -e "$dir/new"
failed=0
deny create sh -c 'printf "%s\n" unexpected > "$1"' sh "$dir/new" || failed=1
deny modify sh -c 'printf "%s\n" unexpected >> "$1"' sh "$file" || failed=1
deny delete rm "$delete_file" || failed=1
test ! -e "$dir/new" || failed=1
printf '%s\n' "$expected" | cmp - "$file" || failed=1
printf '%s\n' "$expected" | cmp - "$delete_file" || failed=1
test "$failed" = 0

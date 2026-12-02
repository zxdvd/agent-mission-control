#!/bin/sh
test "$1" = app-server || exit 10
while IFS= read -r message; do
  case "$message" in
    *'"method":"initialize"'*) printf '%s\n' '{"id":1,"result":{}}' ;;
    *'"method":"config/read"'*) printf '%s\n' "$PMC_TEST_MANAGER_NATIVE_CONFIG" ;;
    *'"method":"initialized"'*) ;;
    *) exit 11 ;;
  esac
done

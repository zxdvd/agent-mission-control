#!/bin/sh
case "$*" in
  *--dump-config*)
    for value in "$@"; do
      if [ "$previous" = '--patch' ]; then
        case "$value" in */conversation.json) plugin="$(dirname "$value")/pmc-conversation.mjs" ;; esac
      fi
      previous="$value"
    done
    printf '%s\n' '- id: other-native-plugin' '  disabled: !!js process.platform === "win32"' '- id: headless-runner' "  name: '@deepseek-ai/dsh-headless'" '  disabled: true' '- id: pmc-conversation' "  name: file://$plugin"
    ;;
  *)
    cat > "$FIXTURE_MANAGER_INPUT"
    if [ -n "$PMC_TEST_MANAGER_SUMMARY" ] && grep -q 'operation_result' "$FIXTURE_MANAGER_INPUT"; then
      printf 'PMC_CONVERSATION %s\n' "$PMC_TEST_MANAGER_SUMMARY"
    elif [ -n "$PMC_TEST_MANAGER_DECISION" ]; then
      printf 'PMC_CONVERSATION %s\n' "$PMC_TEST_MANAGER_DECISION"
    else
      printf '%s\n' 'PMC_CONVERSATION "{\"kind\":\"reply\",\"reply\":\"The known work is waiting for review.\"}"'
    fi
    ;;
esac

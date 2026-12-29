#!/bin/sh
# Checks that a commit message follows Conventional Commits, because the type decides the next
# release (see .releaserc.json): feat -> minor, fix/perf/refactor/build/style/revert -> patch,
# docs/test/ci/chore -> none, "!" after the type or a BREAKING CHANGE paragraph -> major.
#
# Usage: check-commit-message.sh <file>   (the commit-msg hook)
#        check-commit-message.sh < message (CI)
set -eu
subject=$(head -n1 "${1:-/dev/stdin}")
case "$subject" in
  "Merge "*|"Revert \""*) exit 0 ;;
esac
if printf '%s\n' "$subject" | grep -Eq '^(build|chore|ci|docs|feat|fix|perf|refactor|revert|style|test)(\([^)]+\))?!?: .+'; then
  exit 0
fi
cat >&2 <<MSG
Commit message must follow Conventional Commits, e.g. "feat: show release dates" or "fix(collector): keep the cursor".
Types: feat fix perf refactor build style revert docs test ci chore. Got:
  $subject
MSG
exit 1

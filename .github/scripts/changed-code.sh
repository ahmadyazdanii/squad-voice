#!/usr/bin/env bash
# Prints "code=true" or "code=false" (for $GITHUB_OUTPUT): whether the change
# under test touches anything but documentation. Pushes and unknown events
# always count as code. On a pull request, HEAD is the merge commit and HEAD^1
# the base branch, so the diff is exactly what the PR changes.
set -euo pipefail
if [ "${EVENT_NAME:-}" != pull_request ]; then
	echo "code=true"
	exit 0
fi
files=$(git diff --name-only HEAD^1 HEAD)
echo "changed files:" >&2
echo "$files" | sed 's/^/  /' >&2
code=false
while IFS= read -r f; do
	[ -n "$f" ] || continue
	case $f in
	*.md | docs/* | .github/release-notes/* | .github/ISSUE_TEMPLATE/* | .github/CODEOWNERS | LICENSE* | NOTICE | THIRD_PARTY_LICENSES.txt) ;;
	*) code=true ;;
	esac
done <<<"$files"
echo "code=$code"

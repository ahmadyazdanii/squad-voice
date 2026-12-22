#!/usr/bin/env bash
# Runs one shard of the repository's tests (used by the "Test" matrix in
# .github/workflows/ci.yml). Every package and every top-level test belongs to
# exactly one shard, so nothing is skipped and nothing is run twice:
#
#   split:<pkg>:<i>/<n>  the i-th of n slices of one package's top-level tests
#                        (sorted by name, every n-th one), for the slow packages
#   group                the packages in GROUP_PKGS below
#   smoke                the real-socket smoke tests (files with the build tag
#                        smoke, tests named TestSmoke*), one package at a time
#   rest                 every package from `go list ./...` that is not split
#                        and not in the group, so a new package runs here
#
# A new test in a split package lands in one slice by its name; a new package
# lands in "rest". Run it from the repository root. Needs bash and go.
#
# It does not run the tests: it prints the arguments for `go test`, one per
# line (information goes to stderr), and the workflow runs go test itself from
# PowerShell. Under Git Bash the relay test of a file that stays locked fails
# (a locked file is read), under PowerShell it passes; so go test must not be
# a child of bash.
set -euo pipefail
export LC_ALL=C

# Packages that are split by test name. Keep in step with the matrix.
SPLIT_PKGS=(squadvoice/internal/engine squadvoice/internal/server)
# Packages run together in one shard.
GROUP_PKGS=(squadvoice/internal/client squadvoice/internal/relay squadvoice/internal/relay/relaytest squadvoice/internal/relayctl)

shard=${1:?usage: test-shard.sh split:<pkg>:<i>/<n> | group | smoke | rest}

all_pkgs() { go list ./...; }

case $shard in
split:*)
	IFS=: read -r _ pkg frac <<<"$shard"
	i=${frac%/*} n=${frac#*/}
	[[ $i =~ ^[0-9]+$ && $n =~ ^[0-9]+$ && $i -ge 1 && $i -le $n ]] || { echo "bad slice $frac" >&2; exit 2; }
	# -list prints Test, Example and Fuzz functions (and Benchmarks, which -run
	# never starts); the trailing "ok <pkg>" line is dropped by the name filter.
	names=$(go test -list '.*' "./$pkg" | grep -E '^(Test|Example|Fuzz)[A-Za-z0-9_]*$' | sort -u)
	[ -n "$names" ] || { echo "no tests found in $pkg" >&2; exit 1; }
	mine=$(echo "$names" | awk -v i="$i" -v n="$n" '(NR - 1) % n == i - 1')
	echo "== $pkg slice $i/$n: $(echo "$mine" | wc -l) of $(echo "$names" | wc -l) tests" >&2
	echo "$mine" | sed 's/^/   /' >&2
	regex="^($(echo "$mine" | paste -sd'|' -))\$"
	printf '%s\n' -count=1 -run "$regex" "./$pkg"
	;;
group)
	echo "== packages: ${GROUP_PKGS[*]}" >&2
	printf '%s\n' -count=1 "${GROUP_PKGS[@]}"
	;;
smoke)
	# Found by the build tag, so a package that gets its first smoke test runs here.
	# ([/][/] because Git Bash rewrites a leading // in an argument.)
	pkgs=$(git grep -lE '^[/][/]go:build smoke' -- '*_test.go' | xargs -n1 dirname | sort -u | sed 's|^|./|')
	[ -n "$pkgs" ] || { echo "no smoke tests found" >&2; exit 1; }
	# A test in a smoke file with another name would never run.
	files=$(git grep -lE '^[/][/]go:build smoke' -- '*_test.go')
	# shellcheck disable=SC2086
	if grep -nE '^func Test' $files | grep -v 'func TestSmoke' >&2; then
		echo "tests in files with the build tag smoke must be named TestSmoke*" >&2
		exit 1
	fi
	echo "== smoke tests in: $pkgs" >&2
	# shellcheck disable=SC2086
	printf '%s\n' -count=1 -p=1 -tags=smoke -run '^TestSmoke' $pkgs
	;;
rest)
	skip=$(printf '%s\n' "${SPLIT_PKGS[@]}" "${GROUP_PKGS[@]}")
	pkgs=$(all_pkgs | grep -vxF "$skip")
	echo "== packages:" >&2
	echo "$pkgs" | sed 's/^/   /' >&2
	# shellcheck disable=SC2086
	printf '%s\n' -count=1 $pkgs
	;;
*)
	echo "unknown shard $shard" >&2
	exit 2
	;;
esac

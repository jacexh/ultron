#!/usr/bin/env bash
# Releases the sub-modules of the repository. The core is tagged v3.x.y by
# CI when a pull request is merged (see docs/release.md); a sub-module in
# directory <dir> is then tagged <dir>/v3.x.y, if it changed since its
# previous tag.
#
#   scripts/release.sh packages v3.1.0          list the sub-module tags that
#                                               core tag v3.1.0 calls for
#   scripts/release.sh packages v3.1.0 --push   create and push them
#   scripts/release.sh packages v3.1.0 [--push] attacker/mqtt
#                                               tag that sub-module alone,
#                                               changed or not
#   scripts/release.sh bump v3.1.0 [<dir>...]   make the sub-modules (all, or
#                                               those given) require core v3.1.0
set -euo pipefail

core=github.com/jacexh/ultron/v3
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

# Directories of the released sub-modules, relative to the root: those of
# go.work, the examples aside, which nobody imports. The workspace is named
# explicitly: with GOWORK=off in the environment go would list the root alone.
submodules() {
	GOWORK="$root/go.work" go list -m -f '{{.Dir}}' | while read -r dir; do
		[ "$dir" = "$root" ] || [ "$dir" = "$root/example" ] || echo "${dir#"$root"/}"
	done
}

required() { # the core version the go.mod file $1 requires
	awk -v core="$core" '$1 == "require" { $1 = ""; sub(/^ /, "") } $1 == core { print $2; exit }' "$1"
}

check_version() {
	[[ $1 =~ ^v3\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || {
		echo "not a v3 version: $1" >&2
		exit 2
	}
}

# builds_released checks that sub-module $1, as it is at commit $2, builds
# against the core it requires as that core was released: inside the
# repository its replace directive builds it against the core next to it,
# which may be newer than what a user of the sub-module gets.
builds_released() {
	local dir=$1 commit=$2 want tmp status=0
	want=$(git show "$commit:$dir/go.mod" | required /dev/stdin)
	if ! git rev-parse -q --verify "refs/tags/$want" >/dev/null; then
		echo "$dir requires $core $want, which is not tagged" >&2
		return 1
	fi
	tmp=$(mktemp -d)
	git worktree add -q --detach "$tmp/core" "$want"
	git worktree add -q --detach "$tmp/tree" "$commit"
	(
		cd "$tmp/tree/$dir"
		go mod edit -replace="$core=$tmp/core"
		GOWORK=off GOFLAGS=-mod=mod go build ./... && GOWORK=off GOFLAGS=-mod=mod go vet ./...
	) || status=1
	git worktree remove --force "$tmp/tree"
	git worktree remove --force "$tmp/core"
	rm -rf "$tmp"
	if [ "$status" -ne 0 ]; then
		echo "$dir does not build against $core $want, the version it requires:" \
			"run scripts/release.sh bump <a released core version> $dir" >&2
	fi
	return "$status"
}

case "${1:-}" in
bump)
	check_version "${2:-}"
	version=$2
	shift 2
	if [ "$#" -eq 0 ]; then
		set -- $(submodules)
	fi
	for dir in "$@"; do
		(cd "$dir" && go mod edit -require="$core@$version")
		echo "$dir requires $core $version"
	done
	;;
packages)
	check_version "${2:-}"
	tag=$2
	shift 2
	push=false only=
	for arg in "$@"; do
		case "$arg" in
		--push) push=true ;;
		*) only=${arg%/} ;;
		esac
	done
	if ! git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
		echo "core tag $tag does not exist" >&2
		exit 1
	fi
	commit=$(git rev-list -n 1 "$tag")
	if [ -n "$only" ] && ! submodules | grep -qx "$only"; then
		echo "$only is not a released sub-module; they are:" $(submodules) >&2
		exit 2
	fi

	new=() failed=()
	for dir in $(submodules); do
		[ -z "$only" ] || [ "$dir" = "$only" ] || continue
		if git rev-parse -q --verify "refs/tags/$dir/$tag" >/dev/null; then
			echo "$dir/$tag exists already" >&2
			continue
		fi
		previous=$(git tag --list "$dir/v3.*" --sort=-v:refname --merged "$commit" | head -n 1)
		if [ -z "$only" ] && [ -n "$previous" ] && git diff --quiet "$previous" "$commit" -- "$dir"; then
			echo "$dir: no change since $previous" >&2
			continue
		fi
		if ! builds_released "$dir" "$commit"; then
			failed+=("$dir")
			continue
		fi
		new+=("$dir/$tag")
	done

	# The sub-modules that can be released are, whatever happened to the
	# others: each is a module of its own.
	if [ "${#new[@]}" -gt 0 ]; then
		printf '%s\n' "${new[@]}"
		if $push; then
			for t in "${new[@]}"; do
				git tag -a "$t" -m "$t" "$commit"
			done
			git push --atomic origin "${new[@]}"
		fi
	fi
	if [ "${#failed[@]}" -gt 0 ]; then
		echo "not tagged: ${failed[*]}" >&2
		exit 1
	fi
	;;
*)
	sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac

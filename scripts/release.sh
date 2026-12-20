#!/usr/bin/env bash
# Releases every module of the repository under one version number.
#
#   scripts/release.sh check           every sub-module requires the same core version
#   scripts/release.sh bump v3.1.0     make every sub-module require core v3.1.0
#   scripts/release.sh tags v3.1.0     list the tags of the release
#   scripts/release.sh tags v3.1.0 --create
#                                      create them (locally; push them yourself)
#
# The modules are those of go.work. The root module is tagged v3.x.y; a
# sub-module in directory <dir> is tagged <dir>/v3.x.y. See docs/release.md.
set -euo pipefail

core=github.com/jacexh/ultron/v3
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

# Directories of the sub-modules, relative to the root.
submodules() {
	go list -m -f '{{.Dir}}' | while read -r dir; do
		[ "$dir" = "$root" ] || echo "${dir#"$root"/}"
	done
}

required() { # the core version the module in directory $1 requires
	awk -v core="$core" '$1 == "require" { $1 = ""; sub(/^ /, "") } $1 == core { print $2; exit }' "$1/go.mod"
}

check_version() {
	[[ $1 =~ ^v3\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || {
		echo "not a v3 version: $1" >&2
		exit 2
	}
}

case "${1:-}" in
check)
	versions=$(for dir in $(submodules); do
		echo "$(required "$dir") $dir"
	done)
	echo "$versions"
	if [ "$(echo "$versions" | awk '{print $1}' | sort -u | wc -l)" -ne 1 ]; then
		echo "the sub-modules require different versions of $core" >&2
		exit 1
	fi
	;;
bump)
	check_version "${2:-}"
	for dir in $(submodules); do
		(cd "$dir" && go mod edit -require="$core@$2")
	done
	"$0" check
	;;
tags)
	check_version "${2:-}"
	tags=("$2")
	for dir in $(submodules); do
		tags+=("$dir/$2")
	done
	if [ "${3:-}" = "--create" ]; then
		"$0" check >/dev/null
		for dir in $(submodules); do
			if [ "$(required "$dir")" != "$2" ]; then
				echo "$dir requires $core $(required "$dir"), not $2: run scripts/release.sh bump $2 first" >&2
				exit 1
			fi
		done
		for tag in "${tags[@]}"; do
			git tag -a "$tag" -m "$tag"
		done
		echo "created: ${tags[*]}"
		echo "push them with: git push origin ${tags[*]}"
	else
		printf '%s\n' "${tags[@]}"
	fi
	;;
*)
	sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
	;;
esac

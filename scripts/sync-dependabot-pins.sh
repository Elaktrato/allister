#!/usr/bin/env bash
# Bring the pin records in step with a Dependabot image or action update.
# Dependabot changes the Dockerfile's FROM lines and the workflows' `uses:`
# SHAs; the guard tests also want scripts/go.sh, scripts/ci.sh, README.md,
# PINS.md (and for a Go image update go.mod's toolchain line) to agree. This
# compares the working tree with BASE (default origin/main) and carries each
# changed reference into those files. It only copies references Dependabot
# already wrote; it resolves nothing over the network.
#
# Usage: scripts/sync-dependabot-pins.sh [BASE]
set -euo pipefail

cd "$(dirname "$0")/.."
base=${1:-origin/main}
git rev-parse --verify --quiet "$base^{commit}" >/dev/null || {
	echo "sync-dependabot-pins: unknown base $base" >&2
	exit 2
}

# replace OLD NEW FILE...: literal (not regex) replacement in each file. A
# match followed by a digit is left alone, so go1.27.1 never matches the
# start of go1.27.10.
replace() {
	local old=$1 new=$2 f
	shift 2
	for f in "$@"; do
		[ -f "$f" ] || continue
		OLD="$old" NEW="$new" awk '
			BEGIN { o = ENVIRON["OLD"]; n = ENVIRON["NEW"] }
			{
				out = ""; s = $0
				while ((i = index(s, o)) > 0) {
					next_char = substr(s, i + length(o), 1)
					if (next_char ~ /[0-9]/) { out = out substr(s, 1, i + length(o) - 1) }
					else { out = out substr(s, 1, i - 1) n }
					s = substr(s, i + length(o))
				}
				print out s
			}' "$f" >"$f.tmp"
		chmod "$(stat -c '%a' "$f")" "$f.tmp"
		mv "$f.tmp" "$f"
	done
}

ref_re='[a-z0-9][a-z0-9._/-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}'

# --- images: the Dockerfile's pinned references, in order, before and after
mapfile -t old_refs < <(git show "$base:Dockerfile" | grep -oE "$ref_re")
mapfile -t new_refs < <(grep -oE "$ref_re" Dockerfile)
if [ "${#old_refs[@]}" -ne "${#new_refs[@]}" ]; then
	echo "sync-dependabot-pins: the Dockerfile has ${#new_refs[@]} pinned images, $base has ${#old_refs[@]}; update by hand" >&2
	exit 1
fi
for i in "${!old_refs[@]}"; do
	old=${old_refs[$i]} new=${new_refs[$i]}
	[ "$old" = "$new" ] && continue
	if [ "${old%%:*}" != "${new%%:*}" ]; then
		echo "sync-dependabot-pins: image $i changed name ($old -> $new); update by hand" >&2
		exit 1
	fi
	echo "image: $old -> $new" >&2
	replace "$old" "$new" scripts/go.sh scripts/ci.sh README.md PINS.md
	old_tag=${old%@*} new_tag=${new%@*}
	if [ "$old_tag" != "$new_tag" ]; then
		# comments and prose name the image by its tag
		replace "$old_tag" "$new_tag" Dockerfile scripts/go.sh README.md PINS.md
		if [ "${old_tag%%:*}" = golang ]; then
			old_go=$(sed -E 's/^golang:([0-9]+\.[0-9]+\.[0-9]+).*/\1/' <<<"$old_tag")
			new_go=$(sed -E 's/^golang:([0-9]+\.[0-9]+\.[0-9]+).*/\1/' <<<"$new_tag")
			if [[ $old_go =~ ^[0-9.]+$ && $new_go =~ ^[0-9.]+$ && $old_go != "$new_go" ]]; then
				echo "go toolchain: $old_go -> $new_go" >&2
				replace "toolchain go$old_go" "toolchain go$new_go" go.mod PINS.md
				replace "Go $old_go" "Go $new_go" PINS.md .github/workflows/codeql.yml
			fi
		fi
	fi
done

# --- actions: repo -> "sha version" from every workflow, before and after
uses_re='uses: [A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40} # v[0-9.]+'
pins() {
	sed -E 's/.*uses: ([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)[^@]*@([0-9a-f]{40}) # (v[0-9.]+).*/\1 \2 \3/' | sort -u
}
old_actions=$(for f in $(git ls-tree --name-only "$base" .github/workflows/); do git show "$base:$f"; done | grep -oE "$uses_re" | pins || true)
new_actions=$(cat .github/workflows/*.yml | grep -oE "$uses_re" | pins || true)
while read -r repo sha version; do
	[ -n "$repo" ] || continue
	if grep -qxF "$repo $sha $version" <<<"$old_actions"; then
		continue
	fi
	echo "action: $repo -> $version $sha" >&2
	REPO="$repo" ROW="| \`$repo\` | \`$version\` | \`$sha\` |" awk '
		BEGIN { p = "| `" ENVIRON["REPO"] "` |" }
		index($0, p) == 1 { print ENVIRON["ROW"]; next }
		{ print }' PINS.md >PINS.md.tmp
	mv PINS.md.tmp PINS.md
done <<<"$new_actions"

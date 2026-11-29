#!/bin/sh
# Turns the entries under `## [Unreleased]` in CHANGELOG.md into a new version (automatic
# releases, auto-release.yml, ADR-039).
#
#   scripts/changelog-release.sh [--date YYYY-MM-DD] [CHANGELOG.md]
#
# Without entries ("- …" lines) under [Unreleased] nothing changes and the output is empty.
# Otherwise the next version is computed from the newest one (scripts/changelog-version.sh):
#   - major for a "### Removed" section or an entry with "BREAKING" (minor before 1.0.0),
#   - minor for a "### Added" section,
#   - patch otherwise (Fixed, Changed, Security, …).
# After a pre-release (X.Y.Z-rc.N) the next version is X.Y.Z.
# The file gets an empty [Unreleased], the heading `## [X.Y.Z] – <date>` and the compare links;
# the new version (without "v") is printed on stdout.
set -eu

date=$(date -u +%F)
if [ "${1:-}" = "--date" ]; then
	date=$2
	shift 2
fi
file=${1:-CHANGELOG.md}
here=$(dirname "$0")

previous=$("$here/changelog-version.sh" "$file")
[ -n "$previous" ] || previous=0.0.0

# The [Unreleased] section: from its heading to the next "## [" heading.
section=$(awk '
	/^## \[Unreleased\]$/ { in_section = 1; next }
	in_section && /^## \[/ { exit }
	in_section { print }
' "$file")
if ! printf '%s\n' "$section" | grep -q '^- '; then
	exit 0
fi

core=${previous%%-*}
major=${core%%.*}
rest=${core#*.}
minor=${rest%%.*}
patch=${rest#*.}

if [ "$core" != "$previous" ]; then
	next=$core # finish the pre-release
elif printf '%s\n' "$section" | grep -q -e '^### Removed' -e 'BREAKING'; then
	if [ "$major" -eq 0 ]; then
		next=0.$((minor + 1)).0
	else
		next=$((major + 1)).0.0
	fi
elif printf '%s\n' "$section" | grep -q '^### Added'; then
	next=$major.$((minor + 1)).0
else
	next=$major.$minor.$((patch + 1))
fi

tmp=$(mktemp "${file}.XXXXXX")
trap 'rm -f "$tmp"' EXIT
awk -v next_v="$next" -v prev="$previous" -v date="$date" '
	/^## \[Unreleased\]$/ && !done_heading {
		print
		print ""
		print "## [" next_v "] – " date
		done_heading = 1
		next
	}
	/^\[Unreleased\]: / && !done_link {
		base = $2
		sub(/\/compare\/.*$/, "", base)
		print "[Unreleased]: " base "/compare/v" next_v "...HEAD"
		if (prev == "0.0.0") {
			print "[" next_v "]: " base "/releases/tag/v" next_v
		} else {
			print "[" next_v "]: " base "/compare/v" prev "...v" next_v
		}
		done_link = 1
		next
	}
	{ print }
	END {
		if (!done_heading) { print "changelog-release: no ## [Unreleased] heading" > "/dev/stderr"; exit 1 }
	}
' "$file" >"$tmp"
cat "$tmp" >"$file"
# The result must pass the same checks as a hand-written version.
check=$("$here/changelog-version.sh" "$file")
if [ "$check" != "$next" ]; then
	echo "changelog-release: expected $next as newest version, found ${check:-none}" >&2
	exit 1
fi
printf '%s\n' "$next"

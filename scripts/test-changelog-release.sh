#!/bin/sh
# Tests for changelog-release.sh (run in CI, job "Shell scripts").
set -eu

here=$(cd "$(dirname "$0")" && pwd)
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
fail=0

# changelog <previous version> <unreleased body>
changelog() {
	cat >"$dir/CHANGELOG.md" <<EOF
# Changelog

## [Unreleased]
$2

## [$1] – 2026-11-26

### Added

- Something old.

[Unreleased]: https://github.com/o/r/compare/v$1...HEAD
[$1]: https://github.com/o/r/releases/tag/v$1
EOF
}

# expect <name> <previous> <unreleased body> <expected version or "">
expect() {
	changelog "$2" "$3"
	got=$("$here/changelog-release.sh" --date 2026-12-01 "$dir/CHANGELOG.md") || {
		echo "FAIL $1: script failed"
		fail=1
		return
	}
	if [ "$got" != "$4" ]; then
		echo "FAIL $1: got '$got', want '$4'"
		fail=1
		return
	fi
	echo "ok   $1"
}

expect "added → minor" 0.1.0 "
### Added

- A feature." 0.2.0
expect "fixed → patch" 0.2.0 "
### Fixed

- A bug." 0.2.1
expect "breaking before 1.0 → minor" 0.2.1 "
### Changed

- **BREAKING** renamed a key." 0.3.0
expect "removed after 1.0 → major" 1.4.2 "
### Removed

- An old flag." 2.0.0
expect "added after 1.0 → minor" 1.4.2 "
### Added

- A feature." 1.5.0
expect "pre-release is finished" 1.0.0-rc.2 "
### Fixed

- A bug." 1.0.0
expect "empty → nothing" 0.1.0 "" ""
expect "only headings → nothing" 0.1.0 "
### Added
" ""

# The rewritten file: empty [Unreleased], dated heading, links.
changelog 0.1.0 "
### Added

- A feature."
"$here/changelog-release.sh" --date 2026-12-01 "$dir/CHANGELOG.md" >/dev/null
for want in '^## \[Unreleased\]$' '^## \[0.2.0\] – 2026-12-01$' \
	'^\[Unreleased\]: https://github.com/o/r/compare/v0.2.0...HEAD$' \
	'^\[0.2.0\]: https://github.com/o/r/compare/v0.1.0...v0.2.0$' \
	'^\[0.1.0\]: https://github.com/o/r/releases/tag/v0.1.0$'; do
	if ! grep -q "$want" "$dir/CHANGELOG.md"; then
		echo "FAIL rewritten file lacks $want"
		cat "$dir/CHANGELOG.md"
		fail=1
	fi
done
# Unreleased is empty again: a second run does nothing.
if [ -n "$("$here/changelog-release.sh" "$dir/CHANGELOG.md")" ]; then
	echo "FAIL second run released again"
	fail=1
fi
[ "$fail" -eq 0 ] && echo "all tests passed"
exit "$fail"

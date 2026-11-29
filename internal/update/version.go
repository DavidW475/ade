package update

import (
	"fmt"
	"regexp"
	"strconv"
)

// Version is a release version vX.Y.Z or vX.Y.Z-rc.N.
type Version struct {
	Major, Minor, Patch int
	// RC is the number of a release candidate (0: stable release).
	RC int
}

var versionRE = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-rc\.(\d+))?$`)

// ParseVersion parses a release version. Everything else – "dev", `git describe` output such
// as v0.2.0-3-gabc1234 or a -dirty suffix – is a development build (ok false).
func ParseVersion(s string) (v Version, ok bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false
	}
	n := func(s string) int {
		i, _ := strconv.Atoi(s)
		return i
	}
	v = Version{Major: n(m[1]), Minor: n(m[2]), Patch: n(m[3])}
	if m[4] != "" {
		if v.RC = n(m[4]); v.RC == 0 {
			return Version{}, false
		}
	}
	return v, true
}

// Prerelease reports whether v is a release candidate.
func (v Version) Prerelease() bool { return v.RC > 0 }

// Less reports whether v is older than o. A release candidate comes before its release.
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	if v.Patch != o.Patch {
		return v.Patch < o.Patch
	}
	switch {
	case v.RC == o.RC:
		return false
	case v.RC == 0:
		return false
	case o.RC == 0:
		return true
	}
	return v.RC < o.RC
}

func (v Version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.RC > 0 {
		s += fmt.Sprintf("-rc.%d", v.RC)
	}
	return s
}

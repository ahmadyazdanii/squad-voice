package update

import (
	"errors"
	"strconv"
	"strings"
)

// Version is a parsed semantic version (build metadata is ignored).
type Version struct {
	Major, Minor, Patch uint64
	Pre                 []string // dot-separated pre-release identifiers
}

var errVersion = errors.New("update: invalid version")

// ParseVersion parses MAJOR.MINOR.PATCH[-pre][+build] strictly (no leading
// "v", no leading zeros, at most 64 bytes).
func ParseVersion(s string) (Version, error) {
	var v Version
	if len(s) == 0 || len(s) > 64 {
		return v, errVersion
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		if !validIdents(s[i+1:], false) {
			return v, errVersion
		}
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		if !validIdents(s[i+1:], true) {
			return v, errVersion
		}
		v.Pre = strings.Split(s[i+1:], ".")
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, errVersion
	}
	nums := [3]*uint64{&v.Major, &v.Minor, &v.Patch}
	for i, p := range parts {
		n, ok := numeric(p)
		if !ok {
			return v, errVersion
		}
		*nums[i] = n
	}
	return v, nil
}

func numeric(p string) (uint64, bool) {
	if p == "" || (len(p) > 1 && p[0] == '0') || len(p) > 9 {
		return 0, false
	}
	for _, c := range p {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(p, 10, 64)
	return n, err == nil
}

func validIdents(s string, noLeadingZero bool) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		allDigits := true
		for _, c := range id {
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				allDigits = false
			default:
				return false
			}
		}
		if noLeadingZero && allDigits && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

// Stable reports whether v has no pre-release part.
func (v Version) Stable() bool { return len(v.Pre) == 0 }

// Compare returns -1, 0 or 1 by semantic version precedence.
func (v Version) Compare(o Version) int {
	for _, p := range [][2]uint64{{v.Major, o.Major}, {v.Minor, o.Minor}, {v.Patch, o.Patch}} {
		if p[0] != p[1] {
			if p[0] < p[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(v.Pre) == 0 && len(o.Pre) == 0:
		return 0
	case len(v.Pre) == 0:
		return 1
	case len(o.Pre) == 0:
		return -1
	}
	for i := 0; i < len(v.Pre) && i < len(o.Pre); i++ {
		a, b := v.Pre[i], o.Pre[i]
		an, aok := numeric(a)
		bn, bok := numeric(b)
		var c int
		switch {
		case aok && bok:
			c = cmpU(an, bn)
		case aok:
			c = -1
		case bok:
			c = 1
		default:
			c = strings.Compare(a, b)
		}
		if c != 0 {
			return c
		}
	}
	return cmpU(uint64(len(v.Pre)), uint64(len(o.Pre)))
}

func cmpU(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

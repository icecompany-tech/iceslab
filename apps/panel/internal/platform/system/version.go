// Package system reports the running panel version and upstream release information.
package system

import (
	"cmp"
	"strconv"
	"strings"
)

func versionParts(s string) (core, prerelease []string) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	s, _, _ = strings.Cut(s, "+")
	base, pre, _ := strings.Cut(s, "-")
	if pre != "" {
		prerelease = strings.Split(pre, ".")
	}
	return strings.Split(base, "."), prerelease
}

// The existing release registry accepts short versions and parseInt-style core components.
func component(parts []string, i int) float64 {
	if i >= len(parts) {
		return 0
	}
	s := strings.TrimSpace(parts[i])
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n, _ := strconv.ParseFloat(s[:end], 64)
	return n
}

func numeric(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func newer(latest, current string) bool {
	a, preA := versionParts(latest)
	b, preB := versionParts(current)
	for i := 0; i < max(len(a), len(b)); i++ {
		if order := cmp.Compare(component(a, i), component(b, i)); order != 0 {
			return order > 0
		}
	}
	if len(preA) == 0 || len(preB) == 0 {
		return len(preA) == 0 && len(preB) != 0
	}
	for i := 0; i < min(len(preA), len(preB)); i++ {
		x, y := preA[i], preB[i]
		if x == y {
			continue
		}
		n, m := numeric(x), numeric(y)
		if n && m {
			return component(preA, i) > component(preB, i)
		}
		if n != m {
			return !n
		}
		return x > y
	}
	return len(preA) > len(preB)
}

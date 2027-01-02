package render

import (
	"errors"
	"strconv"
)

// openFrame uses structuredClone, so assigning group.proxies or changing a
// provider is visible through every alias to that same object. Refuse such
// frames until these mutations are mirrored across slots.
func mhCheckAliases(root *mihomoValue) error {
	mutated := make(map[*mihomoValue]bool)
	for _, g := range root.get("proxy-groups").array() {
		mutated[g] = true
	}
	if providers := root.get("proxy-providers"); providers != nil {
		for _, p := range providers.fields {
			if p.value.get("iceslab") != nil {
				mutated[p.value] = true
			}
		}
	}
	var checkMutation func(*mihomoValue, bool) error
	checkMutation = func(v *mihomoValue, shared bool) error {
		shared = shared || v.shared
		if shared && mutated[v] {
			return errors.New("mihomo: alias to a mutable template slot")
		}
		for _, f := range v.fields {
			if err := checkMutation(f.value, shared); err != nil {
				return err
			}
		}
		for _, item := range v.items {
			if err := checkMutation(item, shared); err != nil {
				return err
			}
		}
		return nil
	}
	return checkMutation(root, false)
}

// Parsed anchors are local to each stringifyYaml call. The JS library assigns
// a1, a2, ... in order of the second encounter and omits unused anchors.
func (v *mihomoValue) markShared() bool {
	v.containsShared = v.shared
	for _, f := range v.fields {
		if f.value.markShared() {
			v.containsShared = true
		}
	}
	for _, c := range v.items {
		if c.markShared() {
			v.containsShared = true
		}
	}
	return v.containsShared
}

type mhAnchor struct {
	label   string
	written bool
}

func (w *mhWriter) scope(root *mihomoValue) {
	w.anchors = nil
	if !root.containsShared {
		return
	}
	w.anchors = make(map[*mihomoValue]*mhAnchor)
	count := 0
	var scan func(*mihomoValue)
	scan = func(v *mihomoValue) {
		if !v.containsShared {
			return
		}
		if v.shared {
			if a := w.anchors[v]; a != nil {
				if a.label == "" {
					count++
					a.label = "a" + strconv.Itoa(count)
				}
				return
			}
			w.anchors[v] = new(mhAnchor)
		}
		for _, f := range v.fields {
			scan(f.value)
		}
		for _, c := range v.items {
			scan(c)
		}
	}
	scan(root)
}

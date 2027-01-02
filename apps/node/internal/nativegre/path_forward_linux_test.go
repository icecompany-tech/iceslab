//go:build linux

package nativegre

import (
	"context"
	"errors"
	"testing"
)

func TestCheckGREForwardingSysctls(t *testing.T) {
	paths := map[string]string{
		greIPv4ForwardPath:                       "1\n",
		greIPv4ConfRoot + "/all/rp_filter":       "0\n",
		greIPv4ConfRoot + "/gre-test/rp_filter":  "0\n",
		greIPv4ConfRoot + "/gre-test/forwarding": "1\n",
	}
	var read []string
	reader := func(path string) ([]byte, error) {
		read = append(read, path)
		value, ok := paths[path]
		if !ok {
			return nil, errors.New("missing synthetic sysctl")
		}
		return []byte(value), nil
	}
	if err := checkGREForwardingSysctls(context.Background(), []int{7}, map[int]string{7: "gre-test"}, false, reader); err != nil {
		t.Fatal(err)
	}
	want := []string{
		greIPv4ForwardPath,
		greIPv4ConfRoot + "/all/rp_filter",
		greIPv4ConfRoot + "/gre-test/rp_filter",
		greIPv4ConfRoot + "/gre-test/forwarding",
	}
	if len(read) != len(want) {
		t.Fatalf("read %d sysctls, want %d", len(read), len(want))
	}
	for i := range want {
		if read[i] != want[i] {
			t.Fatalf("read path %d=%q, want %q", i, read[i], want[i])
		}
	}
}

func TestCheckGREForwardingSysctlsUsesEffectiveMaximum(t *testing.T) {
	values := map[string]string{
		greIPv4ForwardPath:                       "1",
		greIPv4ConfRoot + "/all/rp_filter":       "2",
		greIPv4ConfRoot + "/default/rp_filter":   "1",
		greIPv4ConfRoot + "/gre-test/rp_filter":  "1",
		greIPv4ConfRoot + "/default/forwarding":  "1",
		greIPv4ConfRoot + "/gre-test/forwarding": "1",
	}
	reader := func(path string) ([]byte, error) { return []byte(values[path]), nil }
	if err := checkGREForwardingSysctls(context.Background(), []int{7}, map[int]string{7: "gre-test"}, true, reader); err != nil {
		t.Fatal(err)
	}
}

func TestCheckGREForwardingIgnoresDefaultForExistingPath(t *testing.T) {
	values := map[string]string{
		greIPv4ForwardPath:                       "1",
		greIPv4ConfRoot + "/all/rp_filter":       "0",
		greIPv4ConfRoot + "/default/rp_filter":   "1",
		greIPv4ConfRoot + "/default/forwarding":  "0",
		greIPv4ConfRoot + "/gre-test/rp_filter":  "0",
		greIPv4ConfRoot + "/gre-test/forwarding": "1",
	}
	reader := func(path string) ([]byte, error) { return []byte(values[path]), nil }
	if err := checkGREForwardingSysctls(context.Background(), []int{7}, map[int]string{7: "gre-test"}, false, reader); err != nil {
		t.Fatal(err)
	}
}

func TestCheckGREForwardingSysctlsRejectsStrictAndUnknownValues(t *testing.T) {
	base := map[string]string{
		greIPv4ForwardPath:                       "1",
		greIPv4ConfRoot + "/all/rp_filter":       "0",
		greIPv4ConfRoot + "/default/rp_filter":   "0",
		greIPv4ConfRoot + "/gre-test/rp_filter":  "0",
		greIPv4ConfRoot + "/default/forwarding":  "1",
		greIPv4ConfRoot + "/gre-test/forwarding": "1",
	}
	for name, mutate := range map[string]func(map[string]string){
		"forwarding_disabled":           func(values map[string]string) { values[greIPv4ForwardPath] = "0" },
		"all_strict":                    func(values map[string]string) { values[greIPv4ConfRoot+"/all/rp_filter"] = "1" },
		"default_strict":                func(values map[string]string) { values[greIPv4ConfRoot+"/default/rp_filter"] = "1" },
		"interface_strict":              func(values map[string]string) { values[greIPv4ConfRoot+"/gre-test/rp_filter"] = "1" },
		"interface_forwarding_disabled": func(values map[string]string) { values[greIPv4ConfRoot+"/gre-test/forwarding"] = "0" },
		"unknown":                       func(values map[string]string) { values[greIPv4ConfRoot+"/all/rp_filter"] = "9" },
	} {
		t.Run(name, func(t *testing.T) {
			values := make(map[string]string, len(base))
			for path, value := range base {
				values[path] = value
			}
			mutate(values)
			reader := func(path string) ([]byte, error) { return []byte(values[path]), nil }
			if err := checkGREForwardingSysctls(context.Background(), []int{7}, map[int]string{7: "gre-test"}, true, reader); err == nil {
				t.Fatal("unsafe forwarding settings accepted")
			}
		})
	}
}

func TestCheckGREForwardingInterfaceIdentity(t *testing.T) {
	reader := func(string) ([]byte, error) { return []byte("1"), nil }
	for name, test := range map[string]struct {
		interfaces []int
		names      map[int]string
	}{
		"empty":          {nil, map[int]string{7: "gre-test"}},
		"duplicate":      {[]int{7, 7}, map[int]string{7: "gre-test"}},
		"non_positive":   {[]int{0}, map[int]string{0: "gre-test"}},
		"missing_name":   {[]int{7}, map[int]string{}},
		"duplicate_name": {[]int{7, 8}, map[int]string{7: "gre-test", 8: "gre-test"}},
		"slash":          {[]int{7}, map[int]string{7: "gre/test"}},
		"dot":            {[]int{7}, map[int]string{7: ".."}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkGREForwardingSysctls(context.Background(), test.interfaces, test.names, false, reader); err == nil {
				t.Fatal("invalid interface identity accepted")
			}
		})
	}
}

func TestValidGREForwardInterfaceName(t *testing.T) {
	for _, name := range []string{"eth0", "gre-test", "veth.7"} {
		if !validGREForwardInterfaceName(name) {
			t.Fatalf("valid interface name %q rejected", name)
		}
	}
	for _, name := range []string{"", ".", "..", "all", "default", "gre/test", "gre\\test", "gre\x00test"} {
		if validGREForwardInterfaceName(name) {
			t.Fatalf("unsafe interface name %q accepted", name)
		}
	}
}

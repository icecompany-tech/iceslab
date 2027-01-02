package render

import (
	"reflect"
	"testing"
)

func TestBuiltinMihomoFrameMatchesBundledTemplate(t *testing.T) {
	expected, err := parseMihomoFrame("iceslab: {routing: preset}\nproxies:\nproxy-groups:\n  - name: Auto\n    type: url-test\n    url: http://www.gstatic.com/generate_204\n    interval: 300\nrules: [\"MATCH,Auto\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	actual := builtinMihomoFrame()
	if !reflect.DeepEqual(actual, expected) {
		t.Fatal("built-in frame diverged from YAML template")
	}
	actual.root.get("proxy-groups").array()[0].get("name").text = "modified"
	if !reflect.DeepEqual(builtinMihomoFrame(), expected) {
		t.Fatal("proxy group shared between requests")
	}
}

func TestMihomoSeparatorsPreserveLiteralEscapes(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"a\u2028b\u2029c", "\"a\u2028b\u2029c\""},
		{"\\u2028", "\"\\\\u2028\""},
		{"\\u2029\u2028", "\"\\\\u2029\u2028\""},
		{"\\\u2029", "\"\\\\\u2029\""},
	} {
		if got := mihomoJSON(test.input); got != test.want {
			t.Errorf("%q got %q, want %q", test.input, got, test.want)
		}
	}
}

func TestXrayDefaultsAreIndependent(t *testing.T) {
	root, fragment := defaultXray(), xrayFragment()
	log := root.value("log").(frameObject)
	log.set("loglevel", "debug")
	params := fragment.value("settings").(frameObject).value("fragment").(frameObject)
	params.set("length", "1")
	if defaultXray().value("log").(frameObject).value("loglevel") != "warning" ||
		xrayFragment().value("settings").(frameObject).value("fragment").(frameObject).value("length") != "100-200" {
		t.Fatal("Xray defaults shared between requests")
	}
}

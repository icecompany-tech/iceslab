package render_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// testdata/links.json is the old backend's own output (links.mts runs its
// builders): the Go links must equal it byte for byte.
type vectors struct {
	Cases []struct {
		Name string             `json:"name"`
		Kind string             `json:"kind"`
		Opts render.RealityLink `json:"opts"`
		Out  string             `json:"out"`
	} `json:"cases"`
	Remarks []struct {
		URI    string `json:"uri"`
		Remark string `json:"remark"`
		Out    string `json:"out"`
	} `json:"remarks"`
	Plain struct {
		URIs []string `json:"uris"`
		Out  string   `json:"out"`
	} `json:"plain"`
}

func load(t *testing.T) vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/links.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Cases) == 0 {
		t.Fatal("no cases")
	}
	return v
}

func TestTheLinksAreTheOldBackends(t *testing.T) {
	for _, c := range load(t).Cases {
		var got string
		switch c.Kind {
		case "vless":
			got = render.VLESSLink(c.Opts)
		case "trojan":
			got = render.TrojanLink(c.Opts)
		default:
			t.Fatalf("%s: kind %q", c.Name, c.Kind)
		}
		if got != c.Out {
			t.Errorf("%s:\n got  %s\n want %s", c.Name, got, c.Out)
		}
	}
}

func TestARemarkAndThePlainListAreTheOldBackends(t *testing.T) {
	v := load(t)
	for _, r := range v.Remarks {
		if got := render.WithRemark(r.URI, r.Remark); got != r.Out {
			t.Errorf("remark %q:\n got  %s\n want %s", r.Remark, got, r.Out)
		}
	}
	if got := render.PlainList(v.Plain.URIs); got != v.Plain.Out {
		t.Errorf("plain list:\n got  %s\n want %s", got, v.Plain.Out)
	}
}

func TestEncodeURIComponentEdges(t *testing.T) {
	for in, want := range map[string]string{
		"":            "",
		"a b":         "a%20b",
		"!~*'()":      "!~*'()",
		"#&=+/?:@$,;": "%23%26%3D%2B%2F%3F%3A%40%24%2C%3B",
		"ф":           "%D1%84",
	} {
		if got := render.EncodeURIComponent(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

package main

import "testing"

func TestRenderArguments(t *testing.T) {
	r, err := renderArgs([]string{"auto", "--user-agent", "Happ/1", "--client", "base64", "--template="})
	if err != nil || r.Format != "" || r.UserAgent != "Happ/1" || r.Client != "base64" || r.Template == nil || *r.Template != "" {
		t.Fatalf("request flags: %v", err)
	}
	r, err = renderArgs([]string{"singbox"})
	if err != nil || r.Format != "singbox" || r.Template != nil || r.Fragment != nil {
		t.Fatal("explicit format compatibility")
	}
	for _, value := range []string{"0", "1"} {
		r, err := renderArgs([]string{"xrayjson", "--fragment=" + value})
		if err != nil || r.Fragment == nil || *r.Fragment != (value == "1") {
			t.Fatalf("fragment=%q: %v", value, err)
		}
	}
	for _, value := range []string{"", "true", "2"} {
		if _, err := renderArgs([]string{"xrayjson-array", "--fragment=" + value}); err == nil {
			t.Fatalf("accepted fragment=%q", value)
		}
	}
	if _, err := renderArgs([]string{"raw", "unexpected"}); err == nil {
		t.Fatal("accepted extra positional argument")
	}
}

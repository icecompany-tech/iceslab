package bindings

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestParseCreateBinding(t *testing.T) {
	profile, node := uuid.New(), uuid.New()
	in, err := ParseCreate([]byte(`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":"edge.example.test","publicPort":8443,"overrides":{"network":"kcp"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.ProfileID != profile || in.NodeID != node || in.Port != 443 || in.PublicPort == nil || *in.PublicPort != 8443 || !in.Enabled || in.Overrides["network"] != "kcp" {
		t.Fatalf("parsed input=%+v", in)
	}
	emptyHost, err := ParseCreate([]byte(`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":""}`))
	if err != nil || emptyHost.PublicHost != nil {
		t.Fatalf("empty publicHost should be omitted: %+v err=%v", emptyHost, err)
	}
	for _, raw := range []string{
		`{}`, `{"profileId":"bad","nodeId":"` + node.String() + `","port":443}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":0}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":"bad host"}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicPort":65536}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"overrides":null}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"enabled":null}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":"443"}`,
		`{"profileId":"` + strings.ReplaceAll(profile.String(), "-", "") + `","nodeId":"` + node.String() + `","port":443}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":null}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":"","publicPort":0}`,
		`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"publicHost":"","overrides":null}`,
	} {
		if _, err := ParseCreate([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid body %s", raw)
		}
	}
}

func TestParseCreateBindingIgnoresUnknownFields(t *testing.T) {
	profile, node := uuid.New(), uuid.New()
	_, err := ParseCreate([]byte(`{"profileId":"` + profile.String() + `","nodeId":"` + node.String() + `","port":443,"future":true}`))
	if err != nil {
		t.Fatal(err)
	}
}

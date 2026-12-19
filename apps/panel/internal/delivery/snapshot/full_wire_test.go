package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestLargeClientSettingsRoundTrip(t *testing.T) {
	// Distinct user presets can independently exceed the NDJSON line limit.
	match := make([]string, 12000)
	for i := range match {
		match[i] = "domain:" + strings.Repeat("a", 110) + ".example"
	}
	rule := render.DeviceRouteRule{Match: match, Action: "direct"}
	full := &FullSettings{OwnPresets: map[string][]render.DeviceRouteRule{"p": {rule}, "empty": {}}, DomainLists: render.ConfigDomains{Direct: match}}
	s := Snapshot{Format: FormatVersion, BuiltAt: time.Unix(1, 0), DirectHosts: []DirectHost{}, DirectSettings: &DirectSettings{Full: full}}
	encoded, err := Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.DirectSettings.Full, full) {
		t.Fatal("full settings changed during transfer")
	}
}

func TestFullConfigRejectsMultipartNullDomains(t *testing.T) {
	r := configRecordReader{}
	full := &FullSettings{}
	for i, chunk := range [][]byte{bytes.Repeat([]byte(" "), configChunkSize), []byte(" null ")} {
		b, err := json.Marshal(configPartLine{Kind: "fullConfigPart", Part: i + 1, Parts: 2, Data: chunk})
		if err != nil {
			t.Fatal(err)
		}
		err = r.read(b, full)
		if i == 0 && err != nil || i == 1 && !errors.Is(err, ErrBroken) {
			t.Fatalf("part %d: %v", i+1, err)
		}
	}
	if r.domains {
		t.Fatal("null marked the mandatory domain record complete")
	}
}

func TestFullConfigRejectsInterruptedPart(t *testing.T) {
	r := configRecordReader{}
	full := &FullSettings{}
	part := configPartLine{Kind: "fullConfigPart", Preset: "one", Part: 1, Parts: 2, Data: make([]byte, configChunkSize)}
	apply := func() error {
		b, err := json.Marshal(part)
		if err != nil {
			t.Fatal(err)
		}
		return r.read(b, full)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	part.Preset, part.Part, part.Data = "two", 2, []byte("]")
	if err := apply(); !errors.Is(err, ErrBroken) {
		t.Fatal("mixed presets accepted")
	}
}

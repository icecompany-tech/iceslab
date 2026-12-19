package snapshot

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPolicyTemplatePartsAndIsolatedOversizedFrame(t *testing.T) {
	name := "T"
	p := &RequestPolicy{DefaultFormat: "plain", Rules: []RequestRule{{ID: "r", Format: "mihomo", Pattern: "(?i)a", TemplateName: &name}},
		Templates: map[string]map[string]RequestTemplate{"mihomo": {"T": {Type: "mihomo", ID: "t", Name: "T", Body: strings.Repeat("猫", maxTemplateUnits)}}, "singbox": {"bad": {Type: "singbox", ID: "b", Name: "bad", Body: strings.Repeat("x", maxTemplateUnits+1)}}}}
	s := Snapshot{Format: FormatVersion, BuiltAt: time.Unix(0, 0), DirectHosts: []DirectHost{}, DirectSettings: &DirectSettings{Full: &FullSettings{RequestPolicy: p}}}
	lines, err := Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	var pieces int
	for _, b := range bytes.Split(lines, []byte("\n")) {
		var part requestTemplateLine
		if len(b) > maxLine || len(b) > 0 && json.Unmarshal(b, &part) != nil {
			t.Fatal("invalid/oversized line")
		}
		if part.Kind == "requestTemplate" && part.ID == "t" {
			pieces++
			if part.Parts != 3 {
				t.Fatal("large frame not chunked")
			}
		}
	}
	got, err := DecodeLines(bytes.NewReader(lines))
	if err != nil {
		t.Fatal(err)
	}
	cp := got.DirectSettings.Full.RequestPolicy
	if pieces != 3 || cp.Templates["mihomo"]["T"].Body != p.Templates["mihomo"]["T"].Body || !cp.Templates["singbox"]["bad"].Unavailable {
		t.Fatal("independent valid template was lost")
	}
	cl := cp.Clone()
	*cl.Rules[0].TemplateName = "different"
	delete(cl.Templates["mihomo"], "T")
	if *cp.Rules[0].TemplateName != "T" || len(cp.Templates["mihomo"]) != 1 {
		t.Fatal("mutable state shared by cloned policies")
	}
}

func TestPolicyReaderRejectsMixedTruncatedOrDuplicateRecords(t *testing.T) {
	run := func(t *testing.T, mutate func(*requestTemplateLine)) {
		t.Helper()
		var r requestPolicyReader
		settings := &FullSettings{}
		apply := func(kind string, line any) error {
			b, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			return r.read(kind, b, settings)
		}
		if err := apply("requestPolicy", requestPolicyLine{Kind: "requestPolicy", DefaultFormat: "plain", Templates: 1}); err != nil {
			t.Fatal(err)
		}
		record := requestTemplateLine{Type: "mihomo", ID: "t", Name: "T", Part: 1, Parts: 2, Data: bytes.Repeat([]byte("a"), configChunkSize)}
		if err := apply("requestTemplate", record); err != nil {
			t.Fatal(err)
		}
		if r.nextKind() != "requestTemplate" {
			t.Fatal("missing reservation for last chunk")
		}
		record.Part, record.Data = 2, []byte("!")
		mutate(&record)
		if err := apply("requestTemplate", record); !errors.Is(err, ErrBroken) {
			t.Fatal("damaged template assigned")
		}
	}
	run(t, func(row *requestTemplateLine) { row.ID = "other" })
	run(t, func(row *requestTemplateLine) { row.Part = 1 })
	run(t, func(row *requestTemplateLine) { row.Data = nil })
}

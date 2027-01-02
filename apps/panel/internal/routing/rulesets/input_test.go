package rulesets

import "testing"

func TestParseRuleSetInput(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"manual domain", `{"name":"ads","kind":"domain","source":"manual","entries":["domain:example.com","keyword:tracker"]}`, false},
		{"manual ip", `{"name":"private","kind":"ip","source":"manual","entries":["10.0.0.0/8","2001:db8::/32"]}`, false},
		{"url requires url", `{"name":"remote","kind":"domain","source":"url","entries":[]}`, true},
		{"invalid cidr", `{"name":"bad","kind":"ip","source":"manual","entries":["10.0.0.0/99"]}`, true},
		{"invalid domain prefix", `{"name":"bad","kind":"domain","source":"manual","entries":["wild:example.com"]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.body))
			if (err != nil) != tt.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tt.wantErr)
			}
		})
	}
}

func TestParseTrimsEntriesAndDefaultsRefresh(t *testing.T) {
	in, err := Parse([]byte(`{"name":"x","kind":"domain","source":"manual","entries":[" domain:example.com "]}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.RefreshHours != 24 || len(in.Entries) != 1 || in.Entries[0] != "domain:example.com" {
		t.Fatalf("unexpected normalized input: %#v", in)
	}
}

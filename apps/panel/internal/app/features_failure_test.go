package app

import "testing"

func TestClassifyFeatureFailure(t *testing.T) {
	tests := []struct {
		name, output, want string
	}{
		{
			"duplicate node address",
			"\x1b[31mPOST /api/nodes: 409 {\"error\":\"CONFLICT\",\"message\":\"Node with address \\\"127.0.0.1:32123\\\" already exists\"}\x1b[0m\nraw formats",
			"FEATURE_NODE_ADDRESS_CONFLICT",
		},
		{
			"different node conflict",
			"POST /api/nodes: 409 {\"error\":\"CONFLICT\",\"message\":\"Node with name \\\"additional-stats\\\" already exists\"}",
			"FEATURE_RUN_FAILED",
		},
		{
			"same address message on a different route",
			"POST /api/other: 409 {\"error\":\"CONFLICT\",\"message\":\"Node with address \\\"127.0.0.1:32123\\\" already exists\"}",
			"FEATURE_RUN_FAILED",
		},
		{
			"listener busy in synth agent log",
			"{\"level\":\"ERROR\",\"msg\":\"synth-agent stopped\",\"err\":\"node beta: listen tcp 127.0.0.1:32123: bind: address already in use\"}\nraw formats",
			"FEATURE_LISTENER_IN_USE",
		},
		{
			"listener busy on Windows",
			"free port: listen tcp 127.0.0.1:32123: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.",
			"FEATURE_LISTENER_IN_USE",
		},
		{
			"unrelated listener error",
			"listen tcp 127.0.0.1:32123: bind: permission denied",
			"FEATURE_RUN_FAILED",
		},
		{
			"arbitrary stats and add substrings",
			"additional address for user with alias mystats",
			"FEATURE_RUN_FAILED",
		},
		{
			"stats poll after admission",
			"not within 2m30s: the panel has not polled alpha for alice's traffic yet",
			"FEATURE_STATS_OR_ADD",
		},
		{
			"stats adapter failure",
			"{\"level\":\"ERROR\",\"msg\":\"adapter getStats failed\",\"err\":\"synthetic failure\"}",
			"FEATURE_STATS_OR_ADD",
		},
		{
			"add user adapter failure",
			"{\"level\":\"ERROR\",\"msg\":\"adapter addUser failed\",\"err\":\"synthetic failure\"}",
			"FEATURE_STATS_OR_ADD",
		},
		{
			"readmission despite scenario text",
			"refused with \"Subscription is disabled\"\nnot within 2m30s: waiting for readmission and a new poll on alpha",
			"FEATURE_READMISSION_OR_POLL",
		},
		{"node never reached", "alice never reached node alpha", "FEATURE_NODE_NEVER_REACHED"},
		{"node still on", "alice is still on node alpha", "FEATURE_NODE_STILL_ON"},
		{"subscription", "subscription: 403", "FEATURE_SUBSCRIPTION_REFUSED"},
		{"format response", "raw did not include the selected host", "FEATURE_FORMAT_RESPONSE"},
		{"format headers", "missing Subscription-Userinfo", "FEATURE_FORMAT_HEADERS"},
		{"browser response", "browser page unavailable", "FEATURE_FORMAT_BROWSER"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyFeatureFailure(tt.output); got != tt.want {
				t.Errorf("unexpected classification; want %s", tt.want)
			}
		})
	}
}

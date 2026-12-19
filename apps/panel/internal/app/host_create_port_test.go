package app

import "testing"

func TestCascadePortRefusalUsesRequestedTransport(t *testing.T) {
	for _, tc := range []struct {
		transport string
		label     string
	}{
		{transport: "tcp", label: "TCP"},
		{transport: "udp", label: "UDP"},
	} {
		t.Run(tc.transport, func(t *testing.T) {
			refusal := cascadePortRefusal(24001, "node-a", tc.transport, "hop-a")
			if refusal.Status != 409 || refusal.Body["error"] != "PORT_TAKEN_CASCADE" {
				t.Fatalf("refusal=%+v", refusal)
			}
			if got, want := refusal.Body["message"], "Port 24001/"+tc.label+" on node \"node-a\" is the inter-hop link port of cascade \"hop-a\". Cascade link ports are assigned automatically from 24000 up; pick a port outside that range for this profile."; got != want {
				t.Fatalf("message=%v want=%s", got, want)
			}
			conflicts := refusal.Body["conflicts"].([]map[string]any)
			if len(conflicts) != 1 || conflicts[0]["transport"] != tc.transport {
				t.Fatalf("conflicts=%v", conflicts)
			}
		})
	}
}

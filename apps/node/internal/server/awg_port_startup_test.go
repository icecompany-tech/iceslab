package server

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestAWGPortCleanupStartup(t *testing.T) {
	p, _ := shutdownTLS(t)
	p.NodeID = uuid.NewString()
	cfg := Config{Payload: p}
	env := map[string]string{}
	lookup := func(k string) (string, bool) { s, ok := env[k]; return s, ok }
	if ConfigurePortCleanup(&cfg, lookup) != nil || cfg.AWGPortCleanup != nil {
		t.Fatal("implicit port cleanup")
	}
	const dir = "NODE_AWG_PORT_RECEIPT_DIR"
	const gen = "NODE_AWG_PORT_GENERATION"
	const pin = "NODE_AWG_PORT_NFT_SHA256"
	for _, k := range []string{dir, gen, pin, "NODE_AWG_PORT_WITHDRAW"} {
		env[k] = ""
		if ConfigurePortCleanup(&cfg, lookup) == nil || cfg.AWGPortCleanup != nil {
			t.Fatal("partial setup accepted")
		}
		delete(env, k)
	}
	env[dir] = t.TempDir()
	env[gen] = uuid.NewString()
	env[pin] = strings.Repeat("1", 64)
	for _, key := range []string{dir, gen, pin} {
		orig := env[key]
		delete(env, key)
		if ConfigurePortCleanup(&cfg, lookup) == nil || cfg.AWGPortCleanup != nil {
			t.Fatal("incomplete authority")
		}
		env[key] = orig
	}
	if ConfigurePortCleanup(&cfg, lookup) == nil || cfg.AWGPortCleanup != nil {
		t.Fatal("untrusted directory and executable")
	}
}

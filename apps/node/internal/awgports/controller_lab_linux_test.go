package awgports

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The supervisor supplies synthetic authority IDs, not a checkpoint digest.
// The only handoff between the controller and agent is a private socketpair.
func labAuthority(t *testing.T, ns uint64) dnatScope {
	t.Helper()
	fields := strings.Split(os.Getenv("ICESLAB_DNAT_AUTHORITY"), ",")
	if len(fields) != 5 || (os.Getenv("ICESLAB_DNAT_MODE") != "recover" && os.Getenv("ICESLAB_DNAT_EXPECTED") != "") {
		t.Fatal("independent authority required")
	}
	ids := [5]uuid.UUID{}
	for i, s := range fields {
		id, err := uuid.Parse(s)
		if err != nil || id == uuid.Nil {
			t.Fatal("bad installation")
		}
		ids[i] = id
	}
	boot, err := dnatBoot()
	if err != nil {
		t.Fatal("boot identity")
	}
	return dnatScope{Installation: ids[0], Node: ids[1], Generation: ids[2], Boot: boot, Namespace: ns, Reservations: []ReservationRef{{ID: ids[3], Version: 2}, {ID: ids[4], Version: 2}}}
}

func controllerConn(t *testing.T) net.Conn {
	t.Helper()
	n, err := strconv.Atoi(os.Getenv("ICESLAB_DNAT_CHANNEL"))
	if err != nil || n < 3 {
		t.Fatal("control fd")
	}
	file := os.NewFile(uintptr(n), "control")
	if file == nil {
		t.Fatal("missing fd")
	}
	conn, err := net.FileConn(file)
	file.Close()
	if err != nil {
		t.Fatal("control channel")
	}
	t.Cleanup(func() { conn.Close() })
	if _, ok := conn.(*net.UnixConn); !ok || conn.SetDeadline(time.Now().Add(12*time.Second)) != nil {
		t.Fatal("private channel required")
	}
	return conn
}

func labController(t *testing.T, bin, role string, authority dnatScope, phase func(string)) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(bin), "controller")
	if os.Getenv("ICESLAB_DNAT_MODE") == "handover" && (role == "pin" || role == "lookup") {
		dir = filepath.Join(dir, authority.Installation.String())
	}
	if role == "nextpin" {
		dir += "B"
	} else if role == "refuse" {
		dir += "R"
	}
	if (role == "pin" || role == "nextpin" || role == "refuse") && os.Mkdir(dir, 0700) != nil {
		t.Fatal("new controller directory")
	}
	store, err := lockDNAT(dir)
	if err != nil {
		t.Fatal("controller lock")
	}
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	conn := controllerConn(t)
	var sum [32]byte
	switch role {
	case "pin", "nextpin", "refuse":
		var anchor dnatAnchor
		dec := json.NewDecoder(io.LimitReader(conn, 16384))
		dec.DisallowUnknownFields()
		if dec.Decode(&anchor) != nil || !authority.matches(anchor.Scope) {
			t.Fatal("unexpected submission")
		}
		if role == "refuse" {
			authority.Reservations[0].Version++
			if store.pin(authority, anchor) == nil {
				t.Fatal("stale reservation pinned")
			}
			if _, err := os.Lstat(filepath.Join(dir, "anchor")); !os.IsNotExist(err) {
				t.Fatal("unexpected pin")
			}
			break
		}
		if store.pin(authority, anchor) != nil {
			t.Fatal("controller pin")
		}
		sum = anchor.Intent
		if os.Getenv("ICESLAB_E4_PORT_BRIDGE") != "" && role == "pin" {
			if !awaitPanelPin(t, sum) {
				sum = [32]byte{}
			}
		}
	case "lookup":
		sum, err = store.lookup(authority)
		if err != nil {
			t.Fatal("controller lookup")
		}
	case "missing", "stale":
		if role == "stale" {
			authority.Reservations[0].Version++
		}
		sum, err = store.lookup(authority)
		if err == nil || sum != [32]byte{} {
			t.Fatal("unexpected controller proof")
		}
	default:
		t.Fatal("controller role")
	}
	if role == "pin" && os.Getenv("ICESLAB_E4_PORT_BRIDGE") != "" {
		if store.Close() != nil {
			t.Fatal("controller unlock")
		}
		store = nil
	}
	if n, err := conn.Write(sum[:]); err != nil || n != len(sum) {
		t.Fatal("send pin")
	}
	fmt.Println("CONTROL", role)
	phase("done")
}

func labReadPin(t *testing.T, conn net.Conn) [32]byte {
	t.Helper()
	var sum [32]byte
	if _, err := io.ReadFull(conn, sum[:]); err != nil {
		t.Fatal("pin read")
	}
	return sum
}

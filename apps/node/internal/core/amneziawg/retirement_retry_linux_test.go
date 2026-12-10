//go:build linux

package amneziawg

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func TestInterruptedAWGRetirement(t *testing.T) {
	for _, method := range []string{"idle", "retain"} {
		for _, failure := range []string{"before-save", "after-rename", "down"} {
			for _, restart := range []bool{false, true} {
				name := method + "/" + failure
				if restart {
					name += "/restart"
				} else {
					name += "/retry"
				}
				t.Run(name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "awg0.conf")
					cli := &fakeCLI{}
					a := installedAdapter(t, path, cli)
					if err := a.ApplyInbound(51820, inboundJSON(t, "binding-1", 1, nil)); err != nil {
						t.Fatal(err)
					}
					live := true
					oldAbsent := peerInterfaceAbsent
					peerInterfaceAbsent = func(iface string) bool { return iface != "awg0" || !live }
					t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
					failDown := failure == "down"
					cli.handler = func(_ string, args []string) ([]byte, error) {
						if len(args) == 2 && args[0] == "down" && args[1] == "awg0" {
							if failDown {
								return nil, errors.New("test device busy")
							}
							live = false
						}
						return nil, nil
					}
					if failure != "down" {
						a.cfg.writeStateFile = func(path string, data []byte, mode os.FileMode) error {
							if failure == "after-rename" {
								if err := atomicfile.Write(path, data, mode); err != nil {
									return err
								}
							}
							return errors.New("test save failure")
						}
					}
					stop := func() error {
						if method == "retain" {
							return a.RetainInbounds([]string{"another-binding"})
						}
						return a.Idle(context.Background())
					}
					if err := stop(); err == nil || !live {
						t.Fatal("incomplete stop reported success or touched the device before saving state")
					}
					a.cfg.writeStateFile = nil
					failDown = false
					if restart {
						a = installedAdapter(t, path, cli)
						// A failed write before rename left no durable stop request.
						// The next full push retries it. All other cases are recoverable at startup.
						if failure != "before-save" {
							if err := a.Start(context.Background()); err != nil || live {
								t.Fatal("restart did not finish the recorded retirement")
							}
						}
					}
					if err := stop(); err != nil {
						t.Fatal(err)
					}
					if live || a.inboundID != "" {
						t.Fatal("retired binding or device still active")
					}
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatal("bootable configuration survived retirement")
					}
				})
			}
		}
	}
}

func TestAWGStartupSkipsWithdrawnBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "awg0.conf")
	cli := &fakeCLI{}
	a := installedAdapter(t, path, cli)
	if err := a.ApplyInbound(51820, inboundJSON(t, "v1", 1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplyInbound(51830, inboundJSON(t, "v3", 3, fixtureWire(t))); err != nil {
		t.Fatal(err)
	}
	// A new adapter still sees both old keys, as after a crash before
	// the first adapter-local write. Record every attempt to bring a link up.
	boot := installedAdapter(t, path, cli)
	var started []string
	cli.handler = func(_ string, args []string) ([]byte, error) {
		if len(args) == 2 && args[0] == "up" {
			started = append(started, args[1])
		}
		return nil, nil
	}
	oldAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return true }
	t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
	if err := boot.StartWithBindings(context.Background(), []string{"v3"}); err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || started[0] != "awg3" || boot.inboundID != "" || boot.v3.inboundID != "v3" {
		t.Fatalf("start calls %v", started)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("removed binding remained bootable", err)
	}
}

func TestAWGGenerationsRetireIndependently(t *testing.T) {
	for _, method := range []string{"idle", "retain"} {
		t.Run(method, func(t *testing.T) {
			a, dir := twoInterfaceAdapter(t)
			if err := a.ApplyInbound(51820, inboundJSON(t, "v1", 1, nil)); err != nil {
				t.Fatal(err)
			}
			if err := a.ApplyInbound(51830, inboundJSON(t, "v3", 3, fixtureWire(t))); err != nil {
				t.Fatal(err)
			}
			oldAbsent := peerInterfaceAbsent
			peerInterfaceAbsent = func(string) bool { return true }
			t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
			a.cfg.writeStateFile = func(string, []byte, os.FileMode) error { return errors.New("first generation state unavailable") }
			stop := func() error {
				if method == "idle" {
					return a.Idle(context.Background())
				}
				return a.RetainInbounds(nil)
			}
			if err := stop(); err == nil {
				t.Fatal("lost first-generation error")
			}
			if a.inboundID != "v1" || a.v3.inboundID != "" {
				t.Fatal("unaffected generation was not retired")
			}
			if _, err := os.Stat(filepath.Join(dir, "awg3.conf")); !os.IsNotExist(err) {
				t.Fatal("second generation retained bootable configuration", err)
			}
			a.cfg.writeStateFile = nil
			if err := stop(); err != nil || a.inboundID != "" {
				t.Fatal("remaining retirement failed", err)
			}
		})
	}
}

func TestRetiredAWGWithdrawalsRetryIndependently(t *testing.T) {
	for _, landed := range []bool{false, true} {
		label := "before-rename"
		if landed {
			label = "after-rename"
		}
		t.Run(label, func(t *testing.T) {
			oldAbsent := peerInterfaceAbsent
			peerInterfaceAbsent = func(string) bool { return true }
			t.Cleanup(func() { peerInterfaceAbsent = oldAbsent })
			path := filepath.Join(t.TempDir(), "awg0.conf")
			cli := &fakeCLI{}
			a := installedAdapter(t, path, cli)
			if err := a.ApplyInbound(51820, inboundJSON(t, "one", 1, nil)); err != nil {
				t.Fatal(err)
			}
			alice := core.User{UserID: "A", AmneziaWGPublicKey: testWGPubKeyA, AmneziaWGAllowedIP: "10.66.66.2"}
			bob := core.User{UserID: "B", AmneziaWGPublicKey: testWGPubKeyB, AmneziaWGAllowedIP: "10.66.66.3"}
			for _, user := range []core.User{alice, bob} {
				if err := a.AddUser(user); err != nil {
					t.Fatal(err)
				}
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			err = a.stageRetirementLocked()
			a.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			foreign := bytes.Replace(original, []byte("PrivateKey = "+testWGPrivKey), []byte("PrivateKey = "+testWGPubKeyB), 1)
			if bytes.Equal(foreign, original) {
				t.Fatal("test needs a different server key")
			}
			if err := os.WriteFile(path, foreign, 0600); err != nil {
				t.Fatal(err)
			}
			for _, user := range []core.User{alice, bob} {
				if a.SetUserAccess(user, nil, true) == nil {
					t.Fatal("revocation confirmed for an unknown configuration")
				}
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, foreign) || len(a.peers) != 2 {
				t.Fatal("failed withdrawals changed the foreign file or lost a user's peer")
			}
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			a.cfg.writeStateFile = func(path string, data []byte, mode os.FileMode) error {
				if landed {
					if err := atomicfile.Write(path, data, mode); err != nil {
						return err
					}
				}
				return errors.New("test state write failure")
			}
			if a.SetUserAccess(alice, nil, true) == nil {
				t.Fatal("failed write was acknowledged")
			}
			a.cfg.writeStateFile = nil
			for _, user := range []core.User{bob, alice} {
				if err := a.SetUserAccess(user, nil, true); err != nil {
					t.Fatal(err)
				}
			}
			again := installedAdapter(t, path, cli)
			if len(again.peers) != 0 || !again.UserAccessMatches(alice, nil) || !again.UserAccessMatches(bob, nil) {
				t.Fatal("recorded withdrawals do not survive restart")
			}
		})
	}
}

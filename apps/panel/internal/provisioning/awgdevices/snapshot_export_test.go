package awgdevices_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

func exportSnapshots(t *testing.T, owner, profile uuid.UUID, snapshots []awgdevices.Snapshot) {
	t.Helper()
	name := os.Getenv("ICESLAB_E4_AWG_SNAPSHOT_FILE")
	if name == "" {
		return
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		t.Fatal("AWG snapshot export must use a clean absolute file path")
	}
	parent := filepath.Dir(name)
	fi, err := os.Lstat(parent)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatal("AWG snapshot export requires a private 0700 directory")
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		t.Fatal("open private AWG snapshot directory")
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error("close private AWG snapshot directory")
		}
	}()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(fi, opened) || opened.Mode().Perm() != 0o700 {
		t.Fatal("AWG snapshot directory changed before export")
	}

	type device struct {
		DeviceID  uuid.UUID `json:"deviceId"`
		PublicKey string    `json:"publicKey"`
		AllowedIP string    `json:"allowedIp"`
	}
	type frame struct {
		UserID    uuid.UUID `json:"userId"`
		ProfileID uuid.UUID `json:"profileId"`
		Version   int64     `json:"version"`
		Devices   []device  `json:"devices"`
	}
	frames := make([]frame, 0, len(snapshots))
	for _, snap := range snapshots {
		item := frame{UserID: owner, ProfileID: profile, Version: snap.Version, Devices: make([]device, 0, len(snap.Devices))}
		for _, d := range snap.Devices {
			item.Devices = append(item.Devices, device{DeviceID: d.DeviceID, PublicKey: d.PublicKey, AllowedIP: d.PeerIP.String()})
		}
		frames = append(frames, item)
	}
	base := filepath.Base(name)
	file, err := root.OpenFile(base, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("create new AWG snapshot file")
	}
	writeErr := json.NewEncoder(file).Encode(frames)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		if err := root.Remove(base); err != nil {
			t.Error("clean up own incomplete AWG snapshot file")
		}
		t.Fatal("write AWG snapshot fixture")
	}
}

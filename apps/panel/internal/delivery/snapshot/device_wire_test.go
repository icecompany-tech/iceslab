package snapshot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestDevicePartsRoundTrip(t *testing.T) {
	limit := int32(2)
	hashes := make([]string, deviceChunkSize*2+1)
	for i := range hashes {
		h := sha256.Sum256([]byte(fmt.Sprint(i)))
		hashes[i] = hex.EncodeToString(h[:])
	}
	s := Snapshot{Format: FormatVersion, BuiltAt: time.Now(), Users: []contract.UserRecord{
		{ID: "one", HWID: &contract.HWIDSnapshot{Limit: &limit, DeviceHashes: hashes}},
		{ID: "zero", HWID: &contract.HWIDSnapshot{DeviceHashes: []string{}}},
		{ID: "old"},
	}}
	data, err := Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeLines(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	sorted := slices.Clone(hashes)
	slices.Sort(sorted)
	if !slices.Equal(got.Users[0].HWID.DeviceHashes, sorted) || *got.Users[0].HWID.Limit != limit || got.Users[1].HWID.DeviceHashes == nil || got.Users[2].HWID != nil {
		t.Fatal("device records changed during transfer")
	}
	// A recomputed end hash must not turn a malformed device list into a valid snapshot.
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for _, edit := range []func([]string) []string{
		func(a []string) []string { return append(a[:2], a[3:]...) },
		func(a []string) []string {
			a[2] = strings.Replace(a[2], `"userId":"one"`, `"userId":"zero"`, 1)
			return a
		},
		func(a []string) []string { a[2] = strings.Replace(a[2], sorted[0], sorted[1], 1); return a },
	} {
		parts := edit(slices.Clone(lines))
		sum := sha256.Sum256([]byte(strings.Join(parts[1:len(parts)-1], "\n") + "\n"))
		parts[len(parts)-1] = fmt.Sprintf(`{"kind":"end","users":3,"squads":0,"sha256":"%x"}`, sum)
		if _, err := DecodeLines(strings.NewReader(strings.Join(parts, "\n") + "\n")); !errors.Is(err, ErrBroken) {
			t.Fatal("malformed device list accepted")
		}
	}
}

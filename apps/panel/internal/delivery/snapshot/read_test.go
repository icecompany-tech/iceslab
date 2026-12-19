package snapshot_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func ptr[T any](v T) *T { return &v }

func sample() snapshot.Snapshot {
	expire := time.Date(2026, 12, 31, 23, 59, 59, 123_000_000, time.UTC)
	return snapshot.Snapshot{
		Format:  snapshot.FormatVersion,
		BuiltAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC),
		Squads: []contract.SquadRecord{
			{ID: "00000000-0000-4000-8000-000000000001", Name: "All"},
			{ID: "aaaaaaaa-0000-4000-8000-000000000002", Name: "Базовый <A&B>", HwidDeviceLimit: ptr(int32(3)), RoutingPreset: ptr("ru-direct")},
		},
		Users: []contract.UserRecord{
			{
				ID: "11111111-1111-4111-8111-111111111111", ShortID: "abc", Username: "anna",
				TokenSHA256: strings.Repeat("ab", 32), Status: "active", ExpireAt: &expire,
				TrafficLimitBytes: ptr(int64(10) << 30), TrafficLimitStrategy: "monthly",
				HwidDeviceLimit: ptr(int32(0)), EnabledProtocols: []string{"xray", "hysteria"},
				SquadIDs:    []string{"aaaaaaaa-0000-4000-8000-000000000002"},
				Credentials: contract.Credentials{XrayUUID: "22222222-2222-4222-8222-222222222222", HysteriaPassword: "h", NaivePassword: "n", AmneziawgPrivateKey: "k", AmneziawgPublicKey: "p"},
			},
			{
				ID: "33333333-3333-4333-8333-333333333333", ShortID: "def", Username: "boris",
				TokenSHA256: strings.Repeat("cd", 32), Status: "limited", RevokedAt: ptr(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)),
				TrafficLimitStrategy: "no_reset", CustomRoutingPresetID: ptr("44444444-4444-4444-8444-444444444444"),
				EnabledProtocols: []string{}, SquadIDs: []string{},
			},
		},
	}
}

func TestDecodeRequiresCompleteGzipAndTerminalEnd(t *testing.T) {
	s := sample()
	encoded, err := snapshot.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := snapshot.Lines(s)
	if err != nil {
		t.Fatal(err)
	}
	badCRC := bytes.Clone(encoded)
	badCRC[len(badCRC)-8] ^= 1
	for _, stream := range [][]byte{encoded[:len(encoded)-3], badCRC, gz(t, string(lines)+"{}\n")} {
		if _, err := snapshot.Decode(bytes.NewReader(stream)); !errors.Is(err, snapshot.ErrBroken) {
			t.Fatal("damaged or extended snapshot accepted")
		}
	}
}

func TestARoundTripKeepsEveryField(t *testing.T) {
	in := sample()
	body, err := snapshot.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := snapshot.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("\nin  %+v\nout %+v", in, out)
	}
}

// The format on the wire, line by line. A change here is a change of the format:
// a field added keeps the version, anything a v1 reader would misread raises it.
func TestTheLinesAreTheGolden(t *testing.T) {
	const path = "testdata/snapshot-v1.ndjson"
	got, err := snapshot.Lines(sample())
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs, regenerate with UPDATE_GOLDEN=1:\n%s", path, got)
	}
}

func gz(t *testing.T, lines string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte(lines))
	_ = zw.Close()
	return b.Bytes()
}

func TestANewerFormatIsRefusedBeforeItsRecords(t *testing.T) {
	_, err := snapshot.Decode(bytes.NewReader(gz(t, `{"kind":"header","format":2,"builtAt":"2026-11-10T12:00:00.000Z"}`+"\n"+`{"kind":"user","id":"x"}`+"\n")))
	if !errors.Is(err, snapshot.ErrUnknownFormat) {
		t.Fatalf("%v", err)
	}
}

func TestABrokenStreamIsNeverTaken(t *testing.T) {
	lines, err := snapshot.Lines(sample())
	if err != nil {
		t.Fatal(err)
	}
	all := strings.SplitAfter(string(lines), "\n")
	cut := strings.Join(all[:len(all)-2], "") // without the end line
	tampered := strings.Replace(string(lines), `"username":"anna"`, `"username":"anya"`, 1)
	for name, body := range map[string][]byte{
		"not gzip":         []byte("plain"),
		"empty":            gz(t, ""),
		"no end line":      gz(t, cut),
		"a record changed": gz(t, tampered),
		"header missing":   gz(t, strings.Join(all[1:], "")),
	} {
		if _, err := snapshot.Decode(bytes.NewReader(body)); !errors.Is(err, snapshot.ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A record kind a newer api of the same format adds is read past, not refused: the
// end line still covers it, so a cut stream is still caught.
func TestAKindAddedLaterIsSkipped(t *testing.T) {
	extra := `{"kind":"template","id":"t"}` + "\n"
	sum := sha256.Sum256([]byte(extra))
	body := `{"kind":"header","format":1,"builtAt":"2026-11-10T12:00:00.000Z"}` + "\n" + extra +
		`{"kind":"end","users":0,"squads":0,"sha256":"` + hex.EncodeToString(sum[:]) + `"}` + "\n"
	out, err := snapshot.Decode(bytes.NewReader(gz(t, body)))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Users) != 0 || len(out.Squads) != 0 {
		t.Fatalf("%+v", out)
	}
}

func TestLargeSquadGrantsRequireAllParts(t *testing.T) {
	data := sample()
	data.Users = nil
	data.Squads = data.Squads[:1]
	ids := make([]string, 30000)
	for i := range ids {
		ids[i] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", i)
	}
	g := &contract.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: ids}
	data.Squads[0].HostGrant = g
	encoded, err := snapshot.Lines(data)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := snapshot.DecodeLines(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.Squads[0].HostGrant, g) {
		t.Fatal("lost a grant at a chunk boundary")
	}

	lines := bytes.Split(bytes.TrimSpace(encoded), []byte("\n"))
	if len(lines) < 5 {
		t.Fatal("expected several grant parts")
	}
	// Recompute the stream digest: the parser must reject an incomplete or
	// duplicated set of parts even when the transport checksum is correct.
	for _, corrupt := range []func([][]byte) [][]byte{
		func(x [][]byte) [][]byte { return append(x[:1], x[2:]...) },
		func(x [][]byte) [][]byte { x[2] = x[1]; return x },
		func(x [][]byte) [][]byte { return x[:len(x)-1] },
	} {
		records := corrupt(append([][]byte(nil), lines[1:len(lines)-1]...))
		var wire bytes.Buffer
		wire.Write(lines[0])
		wire.WriteByte('\n')
		content := append(bytes.Join(records, []byte("\n")), '\n')
		wire.Write(content)
		fmt.Fprintf(&wire, `{"kind":"end","users":0,"squads":1,"sha256":"%x"}`+"\n", sha256.Sum256(content))
		if _, err := snapshot.DecodeLines(&wire); !errors.Is(err, snapshot.ErrBroken) {
			t.Fatalf("accepted inconsistent grant parts: %v", err)
		}
	}
}

func TestSquadGrantsRoundTripAndChangeFingerprint(t *testing.T) {
	data := sample()
	last, err := snapshot.Fingerprint(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []*contract.SquadHostGrant{
		{ProfileIDs: []string{"p"}, HostIDs: nil},
		{ProfileIDs: []string{"p"}, HostIDs: []string{}},
		{ProfileIDs: []string{"p"}, HostIDs: []string{"h"}},
		{ProfileIDs: []string{"p2"}, HostIDs: []string{"h"}},
	} {
		data.Squads[0].HostGrant = g
		current, err := snapshot.Fingerprint(data)
		if err != nil || current == last {
			t.Fatalf("fingerprint did not change: %v", err)
		}
		encoded, err := snapshot.Encode(data)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := snapshot.Decode(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded.Squads[0].HostGrant, g) {
			t.Fatal("host grants changed on the wire")
		}
		last = current
	}
}

func TestTheFingerprintIgnoresTheBuildTime(t *testing.T) {
	a, b := sample(), sample()
	b.BuiltAt = b.BuiltAt.Add(time.Hour)
	fa, _ := snapshot.Fingerprint(a)
	fb, _ := snapshot.Fingerprint(b)
	if fa != fb {
		t.Fatal("same data, other fingerprint")
	}
	b.Users[0].Status = "disabled"
	if fc, _ := snapshot.Fingerprint(b); fc == fa {
		t.Fatal("other data, same fingerprint")
	}
}

//go:build linux

package coreinstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
)

const maxJournalRecordBytes = 8192

var (
	errInvalidJournalRecord = errors.New("invalid installation record")
	journalReleaseVersion   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
	journalCaddyVersion     = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)
	journalAWGVersion       = regexp.MustCompile(`^v?(1\.0|3\.1)\.[0-9]+(?:-[0-9]+)?$`)
	journalCommit           = regexp.MustCompile(`^[0-9a-f]{40}$`)
	journalFailureCode      = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// Journal validation is independent of release approval. Keep the output
// shapes of the binary and recipe paths, including historic v-prefixed tags.
func (rec record) valid() bool {
	if _, ok := engines[rec.Engine]; !ok || !UUID.MatchString(rec.ID) ||
		!digestRE.MatchString(rec.Digest) || rec.At.Unix() <= 0 {
		return false
	}
	if rec.Status == "succeeded" {
		return rec.Code == "" && rec.validInstalledVersion()
	}
	if rec.Version != "" || rec.ToolsVersion != "" {
		return false
	}
	switch rec.Status {
	case "queued", "running":
		return rec.Code == ""
	case "failed":
		return journalFailureCode.MatchString(rec.Code)
	case "interrupted":
		return rec.Code == "INSTALL_INTERRUPTED"
	default:
		return false
	}
}

func (rec record) validInstalledVersion() bool {
	if len(rec.Version) > 64 || len(rec.ToolsVersion) > 64 {
		return false
	}
	if rec.Engine == "amneziawg" {
		return journalAWGVersion.MatchString(rec.Version) && journalAWGVersion.MatchString(rec.ToolsVersion) &&
			strings.HasPrefix(strings.TrimPrefix(rec.Version, "v"), "3.1.") ==
				strings.HasPrefix(strings.TrimPrefix(rec.ToolsVersion, "v"), "3.1.")
	}
	if rec.ToolsVersion != "" {
		return false
	}
	switch rec.Engine {
	case "naive":
		return journalCaddyVersion.MatchString(rec.Version)
	case "tproxy-server":
		return journalCommit.MatchString(rec.Version)
	case "xray", "hysteria", "singbox", "mtproto", "mieru":
		// Match the binary ticket token from payload.CoreEnv after selection
		// has removed one leading v. execute compares and stores that token.
		v := rec.Version
		return v != "" && (journalReleaseVersion.MatchString("v"+v) ||
			!strings.HasPrefix(v, "v") && journalReleaseVersion.MatchString(v))
	default:
		return false
	}
}

func readJournalRecord(path, id string) (record, error) {
	raw, err := readJournalFile(path)
	if err != nil {
		return record{}, err
	}
	var rec record
	if !validJournalFields(raw) || strict(raw, &rec) != nil || rec.ID != id || !rec.valid() {
		return record{}, errInvalidJournalRecord
	}
	return rec, nil
}

// A journal entry must be a root-owned regular file with one directory entry.
// Check the opened descriptor so accepting the path alone cannot admit a link.
func readJournalFile(path string) (raw []byte, retErr error) {
	if !owned(path, false) {
		return nil, errInvalidJournalRecord
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errInvalidJournalRecord
	}
	defer func() {
		if err := f.Close(); err != nil && retErr == nil {
			raw, retErr = nil, errInvalidJournalRecord
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return nil, errInvalidJournalRecord
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || st.Nlink != 1 {
		return nil, errInvalidJournalRecord
	}
	raw, err = io.ReadAll(io.LimitReader(f, maxJournalRecordBytes+1))
	if err != nil || len(raw) > maxJournalRecordBytes {
		return nil, errInvalidJournalRecord
	}
	return raw, nil
}

// encoding/json matches struct fields case-insensitively and accepts null
// for scalar fields. Check the decoded field names and types before unmarshaling.
func validJournalFields(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		switch key {
		case "id", "engine", "status", "version", "toolsVersion", "code", "digest", "at":
		default:
			return false
		}
		seen[key] = true
		value, err := dec.Token()
		if _, ok := value.(string); err != nil || !ok {
			return false
		}
	}
	return true
}

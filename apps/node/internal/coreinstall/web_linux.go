//go:build linux

package coreinstall

import (
	"context"
	"os"
	"regexp"
	"syscall"
	"time"
)

// Hashing the three WEB programs belongs on initial discovery and after a file
// replacement. A routine health request only compares file identities and returns
// the last measured commit while the installation has the same fingerprint.
type webFile struct {
	Dev, Ino                uint64
	Size, Modified, Changed int64
}

var webCommit = regexp.MustCompile(`^[a-f0-9]{40}$`)

type webCache struct {
	retryAt  time.Time
	files    [5]webFile
	present  bool
	checking bool
	version  string
}

func webFingerprint() (result [5]webFile, ok bool) {
	for i, name := range []string{"revision", "SHA256SUMS", "caddy", "tproxy-server", "mtproto-proxy"} {
		info, err := os.Lstat("/opt/iceslab/telegram-web/current/" + name)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
			return result, false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 {
			return result, false
		}
		result[i] = webFile{uint64(st.Dev), uint64(st.Ino), info.Size(), info.ModTime().UnixNano(), int64(st.Ctim.Sec)*1e9 + int64(st.Ctim.Nsec)}
	}
	return result, true
}

func (s *service) webVersion() string {
	fingerprint, present := webFingerprint()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !present {
		s.web.present = false
		s.web.version = ""
		return ""
	}
	if s.web.present && s.web.files == fingerprint && (s.web.version != "" || time.Now().Before(s.web.retryAt)) {
		return s.web.version
	}
	if s.web.checking {
		return ""
	}
	s.web.checking = true
	go func(ctx context.Context) {
		measured, ok := probe(ctx, nil, "/bin/bash", Scripts+"/bootstrap-telegram-web.sh", "--installed-version")
		after, exists := webFingerprint()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.web.checking = false
		if !exists || fingerprint != after {
			return
		}
		s.web.present = true
		s.web.files = fingerprint
		s.web.version = ""
		if ok && webCommit.MatchString(measured) {
			s.web.version = measured
		} else {
			s.web.retryAt = time.Now().Add(time.Minute)
		}
	}(s.ctx)
	return ""
}

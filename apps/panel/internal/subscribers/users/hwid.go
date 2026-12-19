package users

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrHWIDUnauthorized  = errors.New("subscription token is no longer current")
	ErrHWIDConfiguration = errors.New("invalid HWID system ceiling")
	ErrHWIDStorage       = errors.New("HWID storage operation failed")
)

func validHWIDTokenHash(hash string) bool {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func validSubscriptionHWID(hwid string) bool {
	if hwid == "" || len(hwid) > 255*3 || !utf8.ValidString(hwid) || strings.ContainsRune(hwid, 0) {
		return false
	}
	// JavaScript's header bound is in UTF-16 code units.
	units := 0
	for _, r := range hwid {
		units++
		if r > 0xffff {
			units++
		}
	}
	return units <= 255
}

func effectiveHWIDLimit(user *int32, squadMax int32) *int32 {
	if user != nil {
		if *user == 0 {
			return nil
		}
		return user
	}
	if squadMax == 0 {
		return nil
	}
	return &squadMax
}

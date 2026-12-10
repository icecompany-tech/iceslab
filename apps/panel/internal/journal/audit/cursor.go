package audit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

var errCursor = errors.New("invalid audit cursor")
var cursorID = regexp.MustCompile(`^[0-9]{1,19}$`)

func encodeCursor(at, id string) string {
	b, _ := json.Marshal([2]string{at, id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw string) (time.Time, int64, error) {
	// Buffer.from(s, "base64url") accepts standard and URL alphabets, padding,
	// separators and a trailing incomplete character.
	raw, _, _ = strings.Cut(raw, "=")
	s := strings.Map(func(c rune) rune {
		switch {
		case c == '-':
			return '+'
		case c == '_':
			return '/'
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/':
			return c
		default:
			return -1
		}
	}, raw)
	if len(s)%4 == 1 {
		s = s[:len(s)-1]
	}
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, 0, errCursor
	}
	var v []string
	if json.Unmarshal(b, &v) != nil || len(v) != 2 || !cursorID.MatchString(v[1]) {
		return time.Time{}, 0, errCursor
	}
	at, err := time.Parse(time.RFC3339Nano, v[0])
	if err != nil || httpjson.ISO(at) != v[0] {
		return time.Time{}, 0, errCursor
	}
	id, err := strconv.ParseInt(v[1], 10, 64)
	if err != nil {
		return time.Time{}, 0, errors.New("audit cursor exceeds database integer range")
	}
	return at, id, nil
}

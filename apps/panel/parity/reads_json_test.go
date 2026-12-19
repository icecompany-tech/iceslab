package parity_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

type readWireAnswer struct {
	Route       string  `json:"route"`
	URL         string  `json:"url"`
	Status      int     `json:"status"`
	ContentType string  `json:"contentType"`
	WireBody    *string `json:"wireBody"`
}

type readNonJSONBody string

func decodeReadJSON(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil {
		return errors.New("expected one JSON value")
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}

func decodeReadBody(data []byte, contentType string) (any, error) {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	// A Fastify restricted-token serializer can emit JSON without setting
	// Content-Type. An omitted header still requires valid JSON in these reads.
	if len(data) == 0 || (mediaType != "" && mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		return readNonJSONBody(data), nil
	}
	var body any
	err := decodeReadJSON(data, &body)
	return body, err
}

func decodeReadAnswers(data []byte) ([]readAnswer, error) {
	var wire []readWireAnswer
	if err := decodeReadJSON(data, &wire); err != nil {
		return nil, err
	}
	answers := make([]readAnswer, 0, len(wire))
	for i, a := range wire {
		if a.WireBody == nil {
			return nil, fmt.Errorf("oracle answer %d has no wire body; regenerate the oracle", i+1)
		}
		body, err := decodeReadBody([]byte(*a.WireBody), a.ContentType)
		if err != nil {
			return nil, fmt.Errorf("oracle answer %d: %w", i+1, err)
		}
		answers = append(answers, readAnswer{Route: a.Route, URL: a.URL, Status: a.Status, Body: body, wireBody: *a.WireBody})
	}
	return answers, nil
}

func TestReadJSONPreservesWireNumbers(t *testing.T) {
	data := []byte(`[{"status":200,"contentType":"application/json","wireBody":"{\"value\":9007199254740993}"}]`)
	answers, err := decodeReadAnswers(data)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(s string) any {
		t.Helper()
		body, err := decodeReadBody([]byte(s), "application/json; charset=utf-8")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	fields := map[string]bool{}
	differs(answers[0].Body, decode(`{"value":9007199254740992}`), "body", fields)
	if len(fields) != 1 || !fields["body.value"] {
		t.Fatalf("distinct wire numbers did not differ at body.value: %v", fields)
	}
	fields = map[string]bool{}
	differs(answers[0].Body, decode(`{"value":9007199254740993}  `), "body", fields)
	if len(fields) != 0 {
		t.Fatal("the same wire number differed")
	}
}

func TestReadJSONBodyBoundaries(t *testing.T) {
	decode := func(s string) any {
		t.Helper()
		got, err := decodeReadBody([]byte(s), "application/json")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	values := []any{decode("null"), decode(""), decode(`""`), decode("[]"), decode("{}")}
	for i, left := range values {
		for j, right := range values {
			fields := map[string]bool{}
			differs(left, right, "body", fields)
			if (len(fields) == 0) != (i == j) {
				t.Errorf("unexpected equality for body forms %d and %d", i, j)
			}
		}
	}
	withoutHeader, err := decodeReadBody([]byte(`{"value":9007199254740993}`), "")
	if err != nil || canonical(withoutHeader) != `{"value":9007199254740993}` {
		t.Fatal("JSON with no Content-Type lost precision")
	}
	if _, err := decodeReadBody([]byte("null garbage"), ""); err == nil {
		t.Fatal("accepted invalid JSON body without Content-Type")
	}
	for _, extra := range []string{"null {}", "null garbage", "   "} {
		if _, err := decodeReadBody([]byte(extra), "application/json"); err == nil {
			t.Errorf("accepted invalid JSON body fixture %q", extra)
		}
	}
	for _, data := range []string{`[] {}`, `[] garbage`, `[{"status":200,"body":null}]`} {
		if _, err := decodeReadAnswers([]byte(data)); err == nil {
			t.Errorf("accepted invalid oracle fixture %q", data)
		}
	}
}

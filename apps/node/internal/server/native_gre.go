package server

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

const maxNativeGRERequestBytes = 64 << 10

var errNativeGREBody = errors.New("invalid native GRE request")

func (s *Server) registerNativeGRE(mux *http.ServeMux) {
	mux.HandleFunc(nativegre.NativeGREPreparePath, nativeGREPost(s, (*nativegre.Control).Prepare))
	mux.HandleFunc(nativegre.NativeGREProbePath, nativeGREPost(s, (*nativegre.Control).Probe))
	mux.HandleFunc(nativegre.NativeGRECommitPath, nativeGREPost(s, (*nativegre.Control).Commit))
	mux.HandleFunc(nativegre.NativeGRERevokePath, nativeGREPost(s, (*nativegre.Control).Revoke))
}

func nativeGREPost[Input, Output any](s *Server, apply func(*nativegre.Control, context.Context, Input) (Output, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.cfg.Payload == nil || !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
			writeError(w, http.StatusForbidden, "PANEL_REQUIRED", "verified panel client required")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST only")
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			writeError(w, http.StatusBadRequest, "INVALID_QUERY", "query parameters are not accepted")
			return
		}
		if !s.cfg.NativeGRE.Configured() {
			writeError(w, http.StatusServiceUnavailable, "NATIVE_GRE_UNAVAILABLE", "native GRE executor unavailable")
			return
		}
		command, err := decodeNativeGREBody[Input](http.MaxBytesReader(w, r.Body, maxNativeGRERequestBytes))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request exceeds limit")
			} else {
				writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid native GRE request")
			}
			return
		}
		reply, err := apply(s.cfg.NativeGRE, r.Context(), command)
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, reply)
		case errors.Is(err, nativegre.ErrNativeGREInvalid):
			writeError(w, http.StatusBadRequest, "NATIVE_GRE_INVALID", "invalid native GRE command")
		case errors.Is(err, nativegre.ErrNativeGREConflict):
			writeError(w, http.StatusConflict, "NATIVE_GRE_CONFLICT", "native GRE state conflict")
		case errors.Is(err, nativegre.ErrNativeGREUnready):
			writeError(w, http.StatusConflict, "NATIVE_GRE_UNREADY", "native GRE path unconfirmed")
		default:
			writeError(w, http.StatusServiceUnavailable, "NATIVE_GRE_UNAVAILABLE", "native GRE executor unavailable")
		}
	}
}

// The stdlib struct decoder alone permits case aliases, duplicates, null and
// omitted fields. Check the exact wire shape before the typed decode. These
// requests have a bounded and non-recursive type tree.
func decodeNativeGREBody[T any](src io.Reader) (T, error) {
	var value T
	body, err := io.ReadAll(src)
	if err != nil {
		return value, err
	}
	if !utf8.Valid(body) {
		return value, errNativeGREBody
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := checkNativeGREValue(dec, reflect.TypeFor[T]()); err != nil {
		return value, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return value, errNativeGREBody
	}
	if err := json.Unmarshal(body, &value); err != nil {
		return value, errNativeGREBody
	}
	return value, nil
}

func checkNativeGREValue(dec *json.Decoder, kind reflect.Type) error {
	token, err := dec.Token()
	if err != nil || token == nil {
		return errNativeGREBody
	}
	if kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	if kind == reflect.TypeFor[uuid.UUID]() {
		text, ok := token.(string)
		id, err := uuid.Parse(text)
		if !ok || err != nil || id.String() != text || id == uuid.Nil {
			return errNativeGREBody
		}
		return nil
	}
	if reflect.PointerTo(kind).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		if _, ok := token.(string); ok {
			return nil
		}
		return errNativeGREBody
	}
	switch kind.Kind() {
	case reflect.Struct:
		if token == json.Delim('{') {
			return checkNativeGREObject(dec, kind)
		}
	case reflect.Slice:
		if token == json.Delim('[') {
			for dec.More() {
				if err := checkNativeGREValue(dec, kind.Elem()); err != nil {
					return err
				}
			}
			if end, err := dec.Token(); err == nil && end == json.Delim(']') {
				return nil
			}
		}
	case reflect.String:
		if _, ok := token.(string); ok {
			return nil
		}
	case reflect.Bool:
		if _, ok := token.(bool); ok {
			return nil
		}
	case reflect.Int, reflect.Uint32:
		if _, ok := token.(json.Number); ok {
			return nil
		}
	}
	return errNativeGREBody
}

type nativeGREJSONField struct {
	kind     reflect.Type
	optional bool
}

func nativeGREJSONFields(fields map[string]nativeGREJSONField, kind reflect.Type) {
	for i := range kind.NumField() {
		field := kind.Field(i)
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" && field.Anonymous {
			nativeGREJSONFields(fields, field.Type)
			continue
		}
		fields[name] = nativeGREJSONField{kind: field.Type, optional: options == "omitempty"}
	}
}

func checkNativeGREObject(dec *json.Decoder, kind reflect.Type) error {
	fields := make(map[string]nativeGREJSONField, kind.NumField())
	nativeGREJSONFields(fields, kind)
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		field, exists := fields[name]
		if err != nil || !ok || !exists {
			return errNativeGREBody
		}
		delete(fields, name)
		if err := checkNativeGREValue(dec, field.kind); err != nil {
			return err
		}
	}
	for _, field := range fields {
		if !field.optional {
			return errNativeGREBody
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return errNativeGREBody
	}
	return nil
}

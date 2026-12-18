package gen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

type orderedMember struct {
	key   string
	value orderedValue
}
type orderedValue struct {
	kind    byte
	scalar  []byte
	members []orderedMember
	elems   []orderedValue
}

func decodeOrdered(data []byte) (orderedValue, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := readOrdered(dec)
	if err != nil {
		return orderedValue{}, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return orderedValue{}, fmt.Errorf("trailing JSON value")
		}
		return orderedValue{}, fmt.Errorf("trailing JSON: %w", err)
	}
	return value, nil
}

func readOrdered(dec *json.Decoder) (orderedValue, error) {
	token, err := dec.Token()
	if err != nil {
		return orderedValue{}, fmt.Errorf("read JSON token: %w", err)
	}
	if delim, ok := token.(json.Delim); ok {
		switch delim {
		case '{':
			value := orderedValue{kind: '{'}
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return orderedValue{}, fmt.Errorf("read object key: %w", err)
				}
				key, ok := keyToken.(string)
				if !ok {
					return orderedValue{}, fmt.Errorf("object key is not string")
				}
				child, err := readOrdered(dec)
				if err != nil {
					return orderedValue{}, err
				}
				value.members = append(value.members, orderedMember{key: key, value: child})
			}
			if _, err := dec.Token(); err != nil {
				return orderedValue{}, fmt.Errorf("close JSON object: %w", err)
			}
			return value, nil
		case '[':
			value := orderedValue{kind: '['}
			for dec.More() {
				child, err := readOrdered(dec)
				if err != nil {
					return orderedValue{}, err
				}
				value.elems = append(value.elems, child)
			}
			if _, err := dec.Token(); err != nil {
				return orderedValue{}, fmt.Errorf("close JSON array: %w", err)
			}
			return value, nil
		default:
			return orderedValue{}, fmt.Errorf("unexpected delimiter %q", delim)
		}
	}
	var raw []byte
	switch typed := token.(type) {
	case string:
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(false)
		err = encoder.Encode(typed)
		raw = bytes.TrimSuffix(buffer.Bytes(), []byte{10})
	case json.Number:
		raw = []byte(typed.String())
	case bool:
		raw = []byte(fmt.Sprintf("%t", typed))
	case nil:
		raw = []byte("null")
	default:
		return orderedValue{}, fmt.Errorf("unsupported JSON token %T", token)
	}
	if err != nil {
		return orderedValue{}, fmt.Errorf("encode JSON string: %w", err)
	}
	return orderedValue{kind: 's', scalar: raw}, nil
}

func (value orderedValue) MarshalCompact() []byte {
	var out bytes.Buffer
	switch value.kind {
	case 's':
		out.Write(value.scalar)
	case '[':
		out.WriteByte('[')
		for i, child := range value.elems {
			if i > 0 {
				out.WriteByte(',')
			}
			out.Write(child.MarshalCompact())
		}
		out.WriteByte(']')
	case '{':
		out.WriteByte('{')
		for i, member := range value.members {
			if i > 0 {
				out.WriteByte(',')
			}
			key, _ := json.Marshal(member.key)
			out.Write(key)
			out.WriteByte(':')
			out.Write(member.value.MarshalCompact())
		}
		out.WriteByte('}')
	}
	return out.Bytes()
}

func (value orderedValue) field(key string) (orderedValue, bool) {
	for _, member := range value.members {
		if member.key == key {
			return member.value, true
		}
	}
	return orderedValue{}, false
}

func (value orderedValue) stringValue() (string, bool) {
	if value.kind != 's' {
		return "", false
	}
	var out string
	if err := json.Unmarshal(value.scalar, &out); err != nil {
		return "", false
	}
	return out, true
}

func (value orderedValue) boolValue() (bool, bool) {
	if value.kind != 's' {
		return false, false
	}
	var out bool
	if err := json.Unmarshal(value.scalar, &out); err != nil {
		return false, false
	}
	return out, true
}

func objectValue(members ...orderedMember) orderedValue {
	return orderedValue{kind: '{', members: members}
}
func arrayValue(elems ...orderedValue) orderedValue { return orderedValue{kind: '[', elems: elems} }
func member(key string, value orderedValue) orderedMember {
	return orderedMember{key: key, value: value}
}

func readOrderedFile(path string) (orderedValue, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return orderedValue{}, fmt.Errorf("read %s: %w", path, err)
	}
	value, err := decodeOrdered(data)
	if err != nil {
		return orderedValue{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return value, nil
}

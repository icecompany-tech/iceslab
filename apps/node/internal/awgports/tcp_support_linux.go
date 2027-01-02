package awgports

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
)

const maxKernelBTFBytes = 32 << 20

func kernelHasBoundInactiveTCP() bool {
	file, err := os.Open("/sys/kernel/btf/vmlinux")
	if err != nil {
		return false
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxKernelBTFBytes+1))
	closeErr := file.Close()
	return readErr == nil && closeErr == nil && len(data) <= maxKernelBTFBytes && btfHasBoundInactiveTCP(data)
}

// The pseudo-state was added specifically for inet_diag. Validate its
// kernel enum rather than inferring support from a vendor release string.
func btfHasBoundInactiveTCP(data []byte) bool {
	const headerSize = 24
	order := binary.NativeEndian
	if len(data) < headerSize || order.Uint16(data) != 0xeb9f || data[2] != 1 || data[3] != 0 {
		return false
	}
	header := uint64(order.Uint32(data[4:]))
	if header < headerSize || header > uint64(len(data)) {
		return false
	}
	payload := data[header:]
	typeStart, typeEnd := btfSection(order.Uint32(data[8:]), order.Uint32(data[12:]))
	strStart, strEnd := btfSection(order.Uint32(data[16:]), order.Uint32(data[20:]))
	if typeEnd > strStart || strEnd > uint64(len(payload)) || strStart == strEnd || payload[strStart] != 0 {
		return false
	}
	types, names := payload[typeStart:typeEnd], payload[strStart:strEnd]
	var found bool
	for len(types) > 0 {
		if len(types) < 12 {
			return false
		}
		info := order.Uint32(types[4:])
		kind, count := (info>>24)&31, int(info&0xffff)
		size, ok := btfTypePayloadSize(kind, count)
		if !ok || size > len(types)-12 {
			return false
		}
		if kind == 6 && btfTCPEnum(types[12:12+size], names) { // BTF_KIND_ENUM
			found = true
		}
		types = types[12+size:]
	}
	return found
}

func btfSection(offset, length uint32) (uint64, uint64) {
	start := uint64(offset)
	return start, start + uint64(length)
}

func btfTypePayloadSize(kind uint32, count int) (int, bool) {
	switch kind {
	case 1, 14, 17: // INT, VAR, DECL_TAG
		return 4, true
	case 2, 7, 8, 9, 10, 11, 12, 16, 18: // PTR and other types without payloads
		return 0, true
	case 3: // ARRAY
		return 12, true
	case 4, 5, 15, 19: // STRUCT, UNION, DATASEC, ENUM64
		return 12 * count, true
	case 6, 13: // ENUM, FUNC_PROTO
		return 8 * count, true
	default:
		return 0, false
	}
}

func btfTCPEnum(rows, names []byte) bool {
	var closed, inactive bool
	for len(rows) != 0 {
		offset := binary.NativeEndian.Uint32(rows)
		value := binary.NativeEndian.Uint32(rows[4:])
		rows = rows[8:]
		if uint64(offset) >= uint64(len(names)) {
			return false
		}
		name := names[offset:]
		end := bytes.IndexByte(name, 0)
		if end < 0 {
			return false
		}
		switch string(name[:end]) {
		case "TCP_CLOSE":
			closed = value == 7
		case "TCP_BOUND_INACTIVE":
			inactive = value == tcpBoundInactive
		}
	}
	return closed && inactive
}

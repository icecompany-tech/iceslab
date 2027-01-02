package appsettings

import "encoding/json"

type Edit struct {
	Key   string
	Value json.RawMessage
}

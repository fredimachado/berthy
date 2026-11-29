package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
)

// JSONField returns the encoded member name of a shared contract field.
func JSONField[T any](name string) string {
	field, ok := reflect.TypeFor[T]().FieldByName(name)
	if !ok {
		panic("unknown contract field: " + name)
	}
	key, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	if key == "" {
		return field.Name
	}
	if key == "-" {
		panic("unencoded contract field: " + name)
	}
	return key
}

// SplitJSONMembers records the final occurrence of selected members using
// encoding/json's case folding. It removes the omitted members before typed
// decoding so that earlier occurrences of raw fields cannot affect it.
// All other members retain their order, including duplicates.
func SplitJSONMembers(data []byte, omit []string, observe ...string) ([]byte, map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return nil, nil, errors.New("expected JSON object")
	}
	body := []byte{'{'}
	members := make(map[string]json.RawMessage, len(omit)+len(observe))
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		name := key.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, nil, err
		}
		for _, field := range observe {
			if strings.EqualFold(name, field) {
				members[field] = raw
			}
		}
		skip := false
		for _, field := range omit {
			if strings.EqualFold(name, field) {
				members[field] = raw
				skip = true
			}
		}
		if len(omit) != 0 && !skip {
			if len(body) > 1 {
				body = append(body, ',')
			}
			encoded, _ := json.Marshal(name) //nolint:errcheck // A string member name is always JSON-encodable.
			body = append(body, encoded...)
			body = append(body, ':')
			body = append(body, raw...)
		}
	}
	close, err := dec.Token()
	if err != nil || close != json.Delim('}') || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, nil, errors.New("invalid JSON object")
	}
	if len(omit) == 0 {
		return data, members, nil
	}
	return append(body, '}'), members, nil
}

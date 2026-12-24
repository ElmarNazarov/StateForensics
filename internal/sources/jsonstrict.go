package sources

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"unicode/utf8"
)

// decodeStrict decodes exactly one JSON value from b (SF-FR-03/05/07). It refuses what a
// plain json.Decoder would silently accept or alter: invalid UTF-8 (which would become
// U+FFFD), data after the first value (a second record would be dropped) and duplicate
// object keys (the last value would win). Numbers are kept as json.Number.
func decodeStrict(b []byte) (any, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("malformed JSON")
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			m := map[string]any{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, errors.New("malformed JSON")
				}
				k, ok := kt.(string)
				if !ok {
					return nil, errors.New("malformed JSON")
				}
				if _, dup := m[k]; dup {
					return nil, fmt.Errorf("duplicate JSON key %q", k)
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				m[k] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, errors.New("malformed JSON")
			}
			return m, nil
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, errors.New("malformed JSON")
			}
			return a, nil
		}
		return nil, errors.New("malformed JSON")
	default:
		return t, nil
	}
}

// decodeStrictObject is decodeStrict for a value that must be a JSON object.
func decodeStrictObject(b []byte) (map[string]any, error) {
	v, err := decodeStrict(b)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("JSON value is not an object")
	}
	return m, nil
}

// flattenStrict flattens a decoded JSON value into dotted field names, visiting keys in
// sorted order. Two paths that map to the same name ({"a.b":1,"a":{"b":2}}) are an error
// instead of one silently overwriting the other in map order.
func flattenStrict(v any) (map[string]*string, error) {
	out := map[string]*string{}
	if err := flattenInto("", v, out); err != nil {
		return nil, err
	}
	return out, nil
}

func flattenInto(prefix string, v any, out map[string]*string) error {
	put := func(s *string) error {
		if _, dup := out[prefix]; dup {
			return fmt.Errorf("field name collision %q (a dotted key and a nested object give the same name)", prefix)
		}
		out[prefix] = s
		return nil
	}
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			if err := flattenInto(key, t[k], out); err != nil {
				return err
			}
		}
		return nil
	case []any:
		b, _ := json.Marshal(t)
		s := string(b)
		return put(&s)
	case nil:
		return put(nil)
	case json.Number:
		s := t.String()
		return put(&s)
	case bool:
		s := strconv.FormatBool(t)
		return put(&s)
	case string:
		s := t
		return put(&s)
	}
	return fmt.Errorf("unsupported JSON value %T", v)
}

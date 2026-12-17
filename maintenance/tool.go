package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

const maxToolOutputBytes = 8192

func decodeTool(raw []byte, out any) error {
	if len(raw) > maxToolOutputBytes {
		return fmt.Errorf("tool output exceeds %d bytes", maxToolOutputBytes)
	}
	if !utf8.Valid(raw) {
		return fmt.Errorf("tool output is not valid UTF-8")
	}

	v := reflect.ValueOf(out)
	if !v.IsValid() || v.Kind() != reflect.Ptr || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("tool output target must be a non-nil pointer to a struct")
	}

	if err := validateFlatJSONObject(raw); err != nil {
		return err
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("decode tool output: %w", err)
	}
	return nil
}

func validateFlatJSONObject(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("read tool output: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("tool output must be a JSON object")
	}

	seen := make(map[string]struct{})
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return fmt.Errorf("read tool output field: %w", err)
		}
		key, ok := keyToken.(string)
		if !ok {
			return fmt.Errorf("tool output object contains a non-string key")
		}
		if _, exists := seen[strings.ToLower(key)]; exists {
			return fmt.Errorf("tool output contains duplicate field %q", key)
		}
		seen[strings.ToLower(key)] = struct{}{}

		value, err := dec.Token()
		if err != nil {
			return fmt.Errorf("read tool output field %q: %w", key, err)
		}
		if _, nested := value.(json.Delim); nested {
			return fmt.Errorf("tool output field %q must be a flat JSON value", key)
		}
		switch value.(type) {
		case nil, bool, string, json.Number:
		default:
			return fmt.Errorf("tool output field %q has an invalid JSON value", key)
		}
	}

	end, err := dec.Token()
	if err != nil {
		return fmt.Errorf("finish tool output object: %w", err)
	}
	if delim, ok := end.(json.Delim); !ok || delim != '}' {
		return fmt.Errorf("tool output must be a JSON object")
	}

	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("tool output contains trailing data")
		}
		return fmt.Errorf("tool output contains trailing data: %w", err)
	}
	return nil
}

package store

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Input is a decoded JSON object. A missing field and a null one are treated the same,
// except for "assignee", where null clears it.
type Input = map[string]any

const (
	defaultMax = 200
	bodyMax    = 20_000
)

func asInput(raw any) (Input, error) {
	input, ok := raw.(Input)
	if !ok || input == nil {
		return nil, inputErrorf("Expected a JSON object")
	}
	return input, nil
}

// text returns the trimmed value, or nil if the field isn't there.
func text(input Input, field string, max int) (*string, error) {
	value, ok := input[field]
	if !ok || value == nil {
		return nil, nil
	}
	s, ok := value.(string)
	if !ok {
		return nil, inputErrorf("%q must be a string", field)
	}
	if !storable(s) {
		return nil, inputErrorf("%q must be valid UTF-8 text without null characters", field)
	}
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > max {
		return nil, inputErrorf("%q is longer than %d characters", field, max)
	}
	return &s, nil
}

func requiredText(input Input, field string, max int) (string, error) {
	value, err := text(input, field, max)
	if err != nil {
		return "", err
	}
	if value == nil {
		return "", inputErrorf("%q is required", field)
	}
	if *value == "" {
		return "", inputErrorf("%q can't be empty", field)
	}
	return *value, nil
}

func oneOf(input Input, field string, allowed []string) (*string, error) {
	value, ok := input[field]
	if !ok || value == nil {
		return nil, nil
	}
	s, ok := value.(string)
	if !ok || !slices.Contains(allowed, s) {
		return nil, inputErrorf("%q must be one of: %s", field, strings.Join(allowed, ", "))
	}
	return &s, nil
}

// assignee reports whether the field was given, and its new value: nil (from "" or null) clears it.
func assignee(input Input) (value *string, given bool, err error) {
	raw, ok := input["assignee"]
	if !ok {
		return nil, false, nil
	}
	if raw == nil {
		return nil, true, nil
	}
	value, err = text(input, "assignee", 64)
	if err != nil || *value == "" {
		return nil, true, err
	}
	return value, true, nil
}

// storable reports whether Postgres accepts s as text.
func storable(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

func or(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

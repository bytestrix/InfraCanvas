package validation

import (
	"errors"
	"strings"
	"testing"
)

func TestExtraParseErrorError(t *testing.T) {
	tests := []struct {
		name    string
		err     *ParseError
		want    []string
		notWant []string
	}{
		{
			name: "with context",
			err: &ParseError{
				Field: "port", Value: "abc", Reason: "invalid integer format", Context: "docker inspect",
			},
			want: []string{"parse error in docker inspect", "field=port", `value="abc"`, "reason=invalid integer format", "context=docker inspect"},
		},
		{
			name: "without context",
			err: &ParseError{
				Field: "count", Value: "", Reason: "empty value",
			},
			want:    []string{"parse error:", "field=count", `value=""`, "reason=empty value"},
			notWant: []string{"context="},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.err.Error()
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("Error() = %q, missing %q", got, w)
				}
			}
			for _, nw := range tt.notWant {
				if strings.Contains(got, nw) {
					t.Errorf("Error() = %q, should not contain %q", got, nw)
				}
			}
		})
	}
}

func TestExtraSafeParseInt64Errors(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantVal int64
		reason  string
	}{
		{"empty", "", 0, "empty value"},
		{"not a number", "abc", 0, "invalid int64 format"},
		{"overflow", "999999999999999999999999", 0, "invalid int64 format"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SafeParseInt64(tt.value, "field", "ctx")
			if err == nil {
				t.Fatal("expected error")
			}
			if got != tt.wantVal {
				t.Errorf("value = %d, want %d", got, tt.wantVal)
			}
			pe, ok := err.(*ParseError)
			if !ok {
				t.Fatalf("expected *ParseError, got %T", err)
			}
			if pe.Reason != tt.reason || pe.Field != "field" || pe.Context != "ctx" {
				t.Errorf("unexpected ParseError: %+v", pe)
			}
		})
	}
	got, err := SafeParseInt64("-42", "field", "ctx")
	if err != nil || got != -42 {
		t.Errorf("SafeParseInt64(-42) = %d, %v", got, err)
	}
}

func TestExtraSafeParseFloatErrors(t *testing.T) {
	tests := []struct {
		name   string
		value  string
		reason string
	}{
		{"empty", "", "empty value"},
		{"bad", "not-a-float", "invalid float format"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SafeParseFloat(tt.value, "field", "ctx")
			if err == nil || got != 0 {
				t.Fatalf("expected zero + error, got %v, %v", got, err)
			}
			pe := err.(*ParseError)
			if pe.Reason != tt.reason {
				t.Errorf("reason = %q, want %q", pe.Reason, tt.reason)
			}
		})
	}
	for _, tc := range []struct {
		value string
		want  float64
	}{{"3.5", 3.5}, {"-0.25", -0.25}, {"1e3", 1000}} {
		got, err := SafeParseFloat(tc.value, "f", "c")
		if err != nil || got != tc.want {
			t.Errorf("SafeParseFloat(%q) = %v, %v; want %v", tc.value, got, err, tc.want)
		}
	}
}

func TestExtraSafeParseBoolErrors(t *testing.T) {
	for _, tc := range []struct {
		value  string
		reason string
	}{{ "", "empty value" }, {"perhaps", "invalid boolean format"}} {
		got, err := SafeParseBool(tc.value, "flag", "ctx")
		if err == nil || got {
			t.Fatalf("expected false + error for %q, got %v, %v", tc.value, got, err)
		}
		if pe := err.(*ParseError); pe.Reason != tc.reason {
			t.Errorf("reason = %q, want %q", pe.Reason, tc.reason)
		}
	}
	for _, tc := range []struct {
		value string
		want  bool
	}{{"true", true}, {"1", true}, {"FALSE", false}, {"0", false}} {
		got, err := SafeParseBool(tc.value, "flag", "ctx")
		if err != nil || got != tc.want {
			t.Errorf("SafeParseBool(%q) = %v, %v; want %v", tc.value, got, err, tc.want)
		}
	}
}

func TestExtraSafeParseIntEmpty(t *testing.T) {
	got, err := SafeParseInt("", "field", "ctx")
	if err == nil || got != 0 {
		t.Fatalf("expected zero + error, got %d, %v", got, err)
	}
	if pe := err.(*ParseError); pe.Reason != "empty value" {
		t.Errorf("reason = %q", pe.Reason)
	}
}

func TestExtraJSONValidationErrors(t *testing.T) {
	// ValidateJSON rejects malformed JSON but accepts any valid JSON value.
	for _, bad := range []string{"{", "not json", `{"a":}`} {
		if err := ValidateJSON([]byte(bad), "ctx"); err == nil {
			t.Errorf("ValidateJSON(%q) expected error", bad)
		}
	}
	for _, good := range []string{`null`, `[]`, `{"a":1}`, `"string"`, `42`} {
		if err := ValidateJSON([]byte(good), "ctx"); err != nil {
			t.Errorf("ValidateJSON(%q) unexpected error: %v", good, err)
		}
	}

	// SafeUnmarshalJSON reports malformed JSON with the failing bytes in the error.
	var target struct {
		A int `json:"a"`
	}
	err := SafeUnmarshalJSON([]byte(`{"a":`), &target, "ctx")
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	if pe, ok := err.(*ParseError); !ok || !strings.Contains(pe.Reason, "unmarshal failed") {
		t.Errorf("unexpected error: %v", err)
	}
	if err := SafeUnmarshalJSON([]byte(`{"a":7}`), &target, "ctx"); err != nil || target.A != 7 {
		t.Errorf("valid unmarshal = %+v, %v", target, err)
	}
}

func TestExtraLogParseError(t *testing.T) {
	// The function only logs; these calls exercise all branches without panicking.
	LogParseError(&ParseError{Field: "f", Value: "v", Reason: "r", Context: "c"}, "extra")
	LogParseError(&ParseError{Field: "f", Value: "v", Reason: "r"}, "")
	LogParseError(errors.New("plain error"), "ctx")
	LogParseError(nil, "ctx")
}

func TestExtraValidateCommandOutputAndSplitHelpers(t *testing.T) {
	if err := ValidateCommandOutput("hello world", "world", "ctx"); err != nil {
		t.Errorf("expected match: %v", err)
	}
	if err := ValidateCommandOutput("hello", "", "ctx"); err != nil {
		t.Errorf("empty expected substring should pass: %v", err)
	}
	if err := ValidateCommandOutput("hello", "missing", "ctx"); err == nil {
		t.Error("expected missing substring error")
	}

	lines, err := SafeSplitLines("  a \n\n b \n", "ctx")
	if err != nil || len(lines) != 2 || lines[0] != "a" || lines[1] != "b" {
		t.Errorf("SafeSplitLines = %v, %v", lines, err)
	}
	lines, err = SafeSplitLines("   \n\n", "ctx")
	if err != nil || len(lines) != 0 {
		t.Errorf("SafeSplitLines(blank) = %v, %v", lines, err)
	}

	fields, err := SafeSplitFields("a b c", 3, "ctx")
	if err != nil || len(fields) != 3 {
		t.Errorf("SafeSplitFields = %v, %v", fields, err)
	}
	if _, err := SafeSplitFields("a b", 3, "ctx"); err == nil {
		t.Error("expected insufficient fields error")
	}
}

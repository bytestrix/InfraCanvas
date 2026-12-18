package redactor

import (
	"reflect"
	"strings"
	"testing"
)

func TestIsEnabled(t *testing.T) {
	if !NewRedactor(true).IsEnabled() {
		t.Error("enabled redactor should report enabled")
	}
	if NewRedactor(false).IsEnabled() {
		t.Error("disabled redactor should report disabled")
	}
}

func TestRedactEnvVarsEnabled(t *testing.T) {
	r := NewRedactor(true)
	env := map[string]string{
		"DB_PASSWORD": "hunter2",
		"PLAIN":       "visible",
		"AWS_KEY_ID":  "AKIA" + strings.Repeat("A", 16),
	}
	got := r.RedactEnvVars(env)
	if got["DB_PASSWORD"] != placeholder || got["AWS_KEY_ID"] != placeholder {
		t.Errorf("sensitive values not redacted: %v", got)
	}
	if got["PLAIN"] != "visible" {
		t.Errorf("plain value changed: %v", got)
	}
	if env["DB_PASSWORD"] != "hunter2" {
		t.Error("RedactEnvVars must not mutate its input")
	}

	// An empty map stays empty.
	if got := r.RedactEnvVars(map[string]string{}); len(got) != 0 {
		t.Errorf("empty env became %v", got)
	}
}

func TestRedactValueRemainingPatterns(t *testing.T) {
	r := NewRedactor(true)

	awsKey := "AKIA" + strings.Repeat("Z", 16)
	if got := r.RedactValue("SOME_ID", awsKey); got != placeholder {
		t.Errorf("AWS key not redacted: %q", got)
	}
	if got := r.RedactValue("SOME_ID", "AKIAshort"); got != "AKIAshort" {
		t.Errorf("short AWS-like value changed: %q", got)
	}

	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abcDEF123_-xyz"
	if got := r.RedactValue("TOKEN_VALUE", jwt); got != placeholder {
		t.Errorf("JWT not redacted: %q", got)
	}

	pk := "-----BEGIN RSA PRIVATE KEY-----\nMIIEvQIBADANBg\n-----END RSA PRIVATE KEY-----"
	if got := r.RedactValue("CERT", pk); got != placeholder {
		t.Errorf("RSA private key not redacted: %q", got)
	}

	longB64 := strings.Repeat("aB3+/", 12) + "a" // 61 base64 characters, word-boundary terminated
	if got := r.RedactValue("BLOB", longB64); got != placeholder {
		t.Errorf("long base64 value not redacted: %q", got)
	}
	shortB64 := strings.Repeat("aB3+/", 3) // 15 chars: below the 20-char gate
	if got := r.RedactValue("BLOB", shortB64); got != shortB64 {
		t.Errorf("short base64 value changed: %q", got)
	}

	// Values that only look long but contain non-base64 characters pass through.
	notB64 := strings.Repeat("aB3+/-", 11) // hyphens break every base64 run
	if got := r.RedactValue("BLOB", notB64); got != notB64 {
		t.Errorf("non-base64 value changed: %q", got)
	}
}

func TestRedactCommandLineRemainingPatterns(t *testing.T) {
	r := NewRedactor(true)
	awsKey := "AKIA" + strings.Repeat("Q", 16)
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.abcDEF123_-xyz"

	cmd := "app --token abc --password=hunter2 " + awsKey + " " + jwt
	got := r.RedactCommandLine(cmd)
	for _, leaked := range []string{"abc", "hunter2", awsKey, jwt} {
		if strings.Contains(got, leaked) {
			t.Errorf("secret %q leaked into %q", leaked, got)
		}
	}
	if !strings.Contains(got, strings.Repeat(placeholder, 1)) {
		t.Errorf("no placeholders in %q", got)
	}

	// The private-key pattern is applied even with surrounding whitespace.
	pk := "-----BEGIN PRIVATE KEY-----\nMIIEvQ\n-----END PRIVATE KEY-----"
	if got := r.RedactCommandLine("cat " + pk + " > /dev/null"); strings.Contains(got, "MIIEvQ") {
		t.Errorf("private key leaked: %q", got)
	}

	// A disabled redactor returns the exact input string.
	off := NewRedactor(false)
	if got := off.RedactCommandLine(cmd); got != cmd {
		t.Errorf("disabled redactor changed command line: %q", got)
	}
}

func TestRedactSlice(t *testing.T) {
	off := NewRedactor(false)
	items := []string{"DB_PASSWORD=hunter2", "plain-value"}
	if got := off.RedactSlice(items); !reflect.DeepEqual(got, items) {
		t.Errorf("disabled RedactSlice changed input: %v", got)
	}

	r := NewRedactor(true)
	awsKey := "AKIA" + strings.Repeat("W", 16)
	in := []string{
		"DB_PASSWORD=hunter2",
		"PLAIN=visible",
		awsKey,
		"no-equals-here",
		"EMPTY=",
		"a=b=c",
	}
	want := []string{
		"DB_PASSWORD=" + placeholder,
		"PLAIN=visible",
		placeholder,
		"no-equals-here",
		"EMPTY=",
		"a=" + placeholder, // key "a" is not sensitive, but "b=c" matches the long-base64 pattern? no - stays unchanged
	}
	// The last item is a non-sensitive key/value pair, so it is preserved.
	want[5] = "a=b=c"
	got := r.RedactSlice(in)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RedactSlice() = %v, want %v", got, want)
	}
	if got := r.RedactSlice(nil); len(got) != 0 {
		t.Errorf("nil slice became %v", got)
	}
}

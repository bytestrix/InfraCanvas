package actions

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// captureActionIO redirects os.Stdin/os.Stdout while fn runs and returns the
// captured stdout. Input is written to stdin before fn is called.
func captureActionIO(t *testing.T, input string, fn func()) string {
	t.Helper()

	origIn, origOut := os.Stdin, os.Stdout

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}

	os.Stdin, os.Stdout = inR, outW
	defer func() {
		os.Stdin, os.Stdout = origIn, origOut
		_ = inR.Close()
		_ = outR.Close()
	}()

	if input != "" {
		if _, err := inW.WriteString(input); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}
	_ = inW.Close()

	fn()

	_ = outW.Close()
	got, err := io.ReadAll(outR)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	return string(got)
}

func TestConfirmActionTableDriven(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantOK     bool
		wantErr    bool
		wantOutput []string
	}{
		{
			name: "yes", input: "yes\n", wantOK: true,
			wantOutput: []string{"Destructive Action Confirmation Required", "Action Type: restart_service", "Target Layer: host", "Target Entity: web", "Namespace: prod", "Parameters:", "  image: nginx:latest", "proceed?"},
		},
		{name: "y", input: "y\n", wantOK: true},
		{name: "uppercase yes", input: "YES\n", wantOK: true},
		{name: "mixed case", input: "YeS\n", wantOK: true},
		{name: "no", input: "no\n", wantOK: false},
		{name: "n", input: "n\n", wantOK: false},
		{name: "blank", input: "maybe\n", wantOK: false},
		{name: "empty line", input: "\n", wantOK: false},
		{name: "EOF", input: "", wantOK: false, wantErr: true},
	}

	action := &Action{
		Type:       ActionRestartService,
		Target:     ActionTarget{Layer: "host", EntityID: "web", Namespace: "prod"},
		Parameters: map[string]string{"image": "nginx:latest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ok bool
			var err error
			out := captureActionIO(t, tt.input, func() {
				ok, err = ConfirmAction(action)
			})
			if (err != nil) != tt.wantErr {
				t.Fatalf("ConfirmAction() err = %v, wantErr %v", err, tt.wantErr)
			}
			if ok != tt.wantOK {
				t.Fatalf("ConfirmAction() = %v, want %v", ok, tt.wantOK)
			}
			for _, want := range tt.wantOutput {
				if !strings.Contains(out, want) {
					t.Errorf("output %q missing %q", out, want)
				}
			}
			if tt.wantErr && !strings.Contains(err.Error(), "failed to read confirmation") {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestConfirmActionOmitsOptionalSections(t *testing.T) {
	out := captureActionIO(t, "no\n", func() {
		ok, err := ConfirmAction(&Action{Type: ActionHostDiskUsage, Target: ActionTarget{Layer: "host", EntityID: "h"}})
		if err != nil || ok {
			t.Fatalf("ConfirmAction() = (%v, %v)", ok, err)
		}
	})
	if strings.Contains(out, "Namespace:") || strings.Contains(out, "Parameters:") {
		t.Fatalf("optional sections should be omitted: %q", out)
	}
}

func TestDisplayActionResultTableDriven(t *testing.T) {
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		result     *ActionResult
		want       []string
		notWant    []string
	}{
		{
			name: "success with output",
			result: &ActionResult{Success: true, Message: "done", Output: "some output", StartTime: start, EndTime: start.Add(1500 * time.Millisecond)},
			want:   []string{"Success: done", "Output:", "some output", "Duration: 1.5s"},
			notWant: []string{"Failed:", "Error:"},
		},
		{
			name: "failure with error",
			result: &ActionResult{Success: false, Message: "oops", Error: "boom", StartTime: start, EndTime: start.Add(time.Second)},
			want:   []string{"Failed: oops", "Error: boom", "Duration: 1s"},
			notWant: []string{"Success:", "Output:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := captureActionIO(t, "", func() { DisplayActionResult(tt.result) })
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("output %q missing %q", out, want)
				}
			}
			for _, unwanted := range tt.notWant {
				if strings.Contains(out, unwanted) {
					t.Errorf("output %q contains unexpected %q", out, unwanted)
				}
			}
		})
	}
}

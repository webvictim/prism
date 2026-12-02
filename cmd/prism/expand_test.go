package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		input string
		want  string
	}{
		{"~/foo/bar", filepath.Join(home, "foo/bar")},
		{"~/", home},
		{"/abs/path", "/abs/path"},
		{"relative/path", "relative/path"},
		{"", ""},
		{"~noslash", "~noslash"},
		{"~", "~"},
	}
	for _, tt := range tests {
		got, err := expandHome(tt.input)
		if err != nil {
			t.Errorf("expandHome(%q) error: %v", tt.input, err)
			continue
		}
		if got != tt.want {
			t.Errorf("expandHome(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// Pi expands a bare ~ too (normalizePath), so prism must for Pi's dir.
func TestPiExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{"~": home, "~/agent": filepath.Join(home, "agent"), "agent": "agent", "~agent": "~agent"} {
		if got, err := piExpandHome(in); err != nil || got != want {
			t.Errorf("piExpandHome(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

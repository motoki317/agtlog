package agy

import (
	"path/filepath"
	"testing"
)

func TestAnnotationTitle(t *testing.T) {
	for _, test := range []struct{ name, input, want string }{
		{"one-line", `title:"Repair the relay"`, "Repair the relay"},
		{"escapes", `title: "Relay \"A\" \\ bay \342\230\203\nNext"`, "Relay \"A\" \\ bay ☃\nNext"},
		{"nested and adjacent", `details {title:"Other"} title: 'Relay ' "manual"`, "Relay manual"},
		{"missing", `summary:"Relay"`, ""},
		{"invalid", `title:"Incomplete`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := annotationTitle(test.input); got != test.want {
				t.Fatalf("annotationTitle = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWorkspacePath(t *testing.T) {
	for _, test := range []struct{ name, input, want string }{
		{"uri", "file:///workspace/relay%20engineering%23control", "/workspace/relay engineering#control"},
		{"localhost", "file://localhost/workspace/relay", "/workspace/relay"},
		{"local path", "/workspace/relay", "/workspace/relay"},
		{"other scheme", "https://example.invalid/workspace", ""},
		{"malformed", "file:///workspace/%ZZ", ""},
		{"empty", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := workspacePath(test.input); got != filepath.FromSlash(test.want) {
				t.Fatalf("workspacePath = %q, want %q", got, test.want)
			}
		})
	}
}

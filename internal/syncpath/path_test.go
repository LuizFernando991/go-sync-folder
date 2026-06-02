package syncpath

import "testing"

func TestCleanAcceptsRelativePaths(t *testing.T) {
	got, err := Clean("docs/readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got != "docs/readme.txt" {
		t.Fatalf("got %q", got)
	}
}

func TestCleanRejectsUnsafePaths(t *testing.T) {
	tests := []string{
		"",
		".",
		"..",
		"../secret",
		"/absolute",
		"a/../../secret",
		"bad\x00path",
	}

	for _, tt := range tests {
		if _, err := Clean(tt); err == nil {
			t.Fatalf("expected error for %q", tt)
		}
	}
}

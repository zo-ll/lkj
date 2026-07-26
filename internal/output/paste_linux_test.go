//go:build linux

package output

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRunEITypeSeparatesTranscriptFromOptions(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "eitype")
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$LKJ_EITYPE_ARGS\"\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LKJ_EITYPE_ARGS", argsFile)

	if err := runEIType(context.Background(), helper, "-starts-with-dash", 0); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	// The transcript stays last and behind "--", so a leading dash is text
	// rather than an option. No --delay is passed at the default of zero,
	// which is what keeps a long transcript down to about 150ms.
	if want := "--\n-starts-with-dash\n"; string(got) != want {
		t.Fatalf("arguments = %q, want %q", got, want)
	}
}

func TestRunEITypePacesKeystrokesWhenAsked(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "eitype")
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$LKJ_EITYPE_ARGS\"\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LKJ_EITYPE_ARGS", argsFile)

	if err := runEIType(context.Background(), helper, "hello", 8); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if want := "--delay\n8\n--\nhello\n"; string(got) != want {
		t.Fatalf("arguments = %q, want %q", got, want)
	}
}

func TestChordArgs(t *testing.T) {
	got, err := chordArgs("ctrl+shift+v")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-M", "ctrl", "-M", "shift", "--", "v"}
	if len(got) != len(want) {
		t.Fatalf("chordArgs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("chordArgs = %v, want %v", got, want)
		}
	}
	if _, err := chordArgs("v"); err == nil {
		t.Fatal("a chord with no modifier should be rejected")
	}
	if _, err := chordArgs("ctrl+"); err == nil {
		t.Fatal("a chord with no key should be rejected")
	}
}

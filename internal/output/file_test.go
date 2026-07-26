package output

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFileSinkWritesPrivateTranscripts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcripts.txt")
	// The contents are transcribed speech, so other users must not be able to
	// read them.
	if err := (File{Path: path}).Send(context.Background(), "something private"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("transcript file mode = %o, want 600", mode)
	}
}

func TestFileSinkTightensExistingTranscriptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcripts.txt")
	if err := os.WriteFile(path, []byte("older speech\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (File{Path: path}).Send(context.Background(), "new speech"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("existing transcript file mode = %o, want 600", mode)
	}
}

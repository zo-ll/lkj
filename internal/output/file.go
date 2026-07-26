package output

import (
	"context"
	"os"
	"strings"
	"time"
)

// File appends transcripts to a file. Its contents are transcribed speech, so
// the file is kept private to the user.
type File struct {
	Path string
}

func (f File) Send(ctx context.Context, text string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	line := time.Now().Format(time.RFC3339) + " " + strings.TrimSpace(text) + "\n"
	file, err := os.OpenFile(f.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	// OpenFile's mode applies only when creating a file. Tighten outputs made
	// by older versions before appending more private speech.
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	_, err = file.WriteString(line)
	return err
}

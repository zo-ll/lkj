package daemon

import (
	"fmt"
	"os"
)

// maxLogBytes caps the daemon log. It records microphone activity and may
// contain transcripts when the user explicitly enables transcript logging.
const maxLogBytes = 5 << 20

// OpenLog opens the daemon log for appending, keeping it private to the user
// and retaining at most one previous generation.
func OpenLog(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("daemon log %s is a symbolic link; refusing to write through it", path)
		}
		if info.Size() > maxLogBytes {
			// One generation of history is enough to debug a failure that just
			// happened. A failed rotation must not silently reopen an oversized
			// or unexpected file.
			if err := os.Rename(path, path+".1"); err != nil {
				return nil, fmt.Errorf("rotate daemon log: %w", err)
			}
			if err := os.Chmod(path+".1", 0o600); err != nil {
				return nil, fmt.Errorf("secure rotated daemon log: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	// A log created before this ran may still be world-readable.
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

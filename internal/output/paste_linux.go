//go:build linux

package output

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// eitype uses the desktop RemoteDesktop portal and libei. Unlike a raw
// uinput device, this path is supported by compositors such as KWin and uses
// the compositor's active keyboard layout.
func newPasteSender() (func(context.Context, string) error, error) {
	return newPasteSenderWith(DefaultPasteOptions())
}

func newPasteSenderWith(opts PasteOptions) (func(context.Context, string) error, error) {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return nil, errors.New("paste output on Linux currently requires a Wayland session and eitype")
	}
	path, err := findEIType()
	if err != nil {
		return nil, errors.New("paste output requires eitype (install with `cargo install eitype`)")
	}
	// Establish or restore the portal session before recording begins. On the
	// first run this is where the compositor presents its authorization dialog;
	// doing it at daemon startup avoids holding a completed transcript hostage
	// behind a permission prompt.
	authorizeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := runEIType(authorizeCtx, path, "", opts.DelayMS); err != nil {
		return nil, fmt.Errorf("authorize focused-app insertion: %w", err)
	}
	if opts.Method == "clipboard" {
		chord, err := chordArgs(opts.Chord)
		if err != nil {
			return nil, err
		}
		clipboard, err := NewClipboard()
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, text string) error {
			// One keystroke regardless of transcript length, so nothing
			// depends on the focused application keeping up with a burst of
			// synthetic keys.
			if err := clipboard.Send(ctx, text); err != nil {
				return err
			}
			return runEITypeArgs(ctx, path, chord)
		}, nil
	}
	return func(ctx context.Context, text string) error {
		return runEIType(ctx, path, text, opts.DelayMS)
	}, nil
}

// chordArgs turns "ctrl+shift+v" into eitype modifier flags plus the key.
func chordArgs(chord string) ([]string, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(chord)), "+")
	if len(parts) < 2 {
		return nil, fmt.Errorf("paste_chord %q needs at least one modifier and a key, such as ctrl+shift+v", chord)
	}
	args := make([]string, 0, len(parts)*2)
	for _, mod := range parts[:len(parts)-1] {
		if mod == "" {
			return nil, fmt.Errorf("paste_chord %q has an empty modifier", chord)
		}
		args = append(args, "-M", mod)
	}
	key := parts[len(parts)-1]
	if key == "" {
		return nil, fmt.Errorf("paste_chord %q has no key", chord)
	}
	return append(args, "--", key), nil
}

func runEIType(ctx context.Context, path, text string, delayMS int) error {
	// eitype's default zero delay types a whole transcript in about 150ms.
	// Pacing the keystrokes costs seconds on a long sentence, so it stays off
	// unless an application is losing characters from the burst.
	args := make([]string, 0, 4)
	if delayMS > 0 {
		args = append(args, "--delay", strconv.Itoa(delayMS))
	}
	return runEITypeArgs(ctx, path, append(args, "--", text))
}

func runEITypeArgs(ctx context.Context, path string, args []string) error {
	cmd := exec.CommandContext(ctx, path, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("insert transcript with eitype: %w: %s", err, output)
	}
	return nil
}

func findEIType() (string, error) {
	if path, err := exec.LookPath("eitype"); err == nil {
		return path, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	sibling := filepath.Join(filepath.Dir(executable), "eitype")
	info, err := os.Stat(sibling)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", errors.New("eitype not found")
	}
	return sibling, nil
}

func pasteText(ctx context.Context, text string) error {
	send, err := newPasteSender()
	if err != nil {
		return err
	}
	return send(ctx, text)
}

func checkPaste() error {
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("paste output on Linux currently requires a Wayland session and eitype")
	}
	_, err := findEIType()
	return err
}

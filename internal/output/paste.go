package output

import (
	"context"
	"fmt"
)

// Paste inserts a transcript into the focused application using the platform's
// layout-aware input mechanism.
type Paste struct{}

type preparedPaste struct {
	send func(context.Context, string) error
}

// PasteOptions selects how a transcript is inserted.
type PasteOptions struct {
	// Method is "type" (a keystroke per character) or "clipboard" (copy, then
	// press Chord).
	Method string
	Chord  string
	// DelayMS paces typed keystrokes.
	DelayMS int
}

func DefaultPasteOptions() PasteOptions {
	return PasteOptions{Method: "type", Chord: "ctrl+shift+v"}
}

// NewPaste resolves the platform helper when the daemon starts so a missing
// desktop integration fails early instead of after an utterance is recorded.
func NewPaste() (Sink, error) { return NewPasteWith(DefaultPasteOptions()) }

func NewPasteWith(opts PasteOptions) (Sink, error) {
	if opts.Method == "" {
		opts.Method = DefaultPasteOptions().Method
	}
	if opts.Chord == "" {
		opts.Chord = DefaultPasteOptions().Chord
	}
	if opts.Method != "type" && opts.Method != "clipboard" {
		return nil, fmt.Errorf("unsupported paste_method %q; use \"type\" or \"clipboard\"", opts.Method)
	}
	send, err := newPasteSenderWith(opts)
	if err != nil {
		return nil, err
	}
	return preparedPaste{send: send}, nil
}

func (Paste) Send(ctx context.Context, text string) error {
	return pasteText(ctx, text)
}

func (p preparedPaste) Send(ctx context.Context, text string) error {
	return p.send(ctx, text)
}

func CheckPaste() error {
	return checkPaste()
}

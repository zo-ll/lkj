package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeRecording struct{ path string }

func (f *fakeRecording) Stop(context.Context) (string, error) { return f.path, nil }
func (f *fakeRecording) Cancel()                              {}

type fakeTranscriber struct{ text string }

func (f fakeTranscriber) Transcribe(context.Context, string) (string, error) { return f.text, nil }

type fakeSink struct{ text chan string }

func (f fakeSink) Send(_ context.Context, text string) error {
	f.text <- text
	return nil
}

func TestServerToggleFlow(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "recording.wav")
	if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "lkj.sock")
	delivered := make(chan string, 1)
	notifications := make(chan string, 8)
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "hello computer"},
		Sink:        fakeSink{text: delivered},
		StartRecording: func(context.Context, string) (Recording, error) {
			return &fakeRecording{path: wav}, nil
		},
		Notify: func(summary, _ string) { notifications <- summary },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	response, err := Send(context.Background(), socket, "toggle")
	if err != nil {
		t.Fatal(err)
	}
	if response.State != "recording" {
		t.Fatalf("start state = %q, want recording", response.State)
	}
	if got := waitForNotification(t, notifications, "Recording"); got != "Recording" {
		t.Fatalf("notification = %q", got)
	}
	response, err = Send(context.Background(), socket, "toggle")
	if err != nil {
		t.Fatal(err)
	}
	if response.State != "idle" {
		t.Fatalf("stop response = %#v", response)
	}
	// Delivery is asynchronous so a second utterance can start immediately.
	select {
	case got := <-delivered:
		if got != "hello computer" {
			t.Fatalf("delivered = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("transcript was never delivered")
	}
	waitForRemoval(t, wav)

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// waitForRemoval polls because the recording is removed just after the sink
// returns, on the delivery goroutine rather than the caller's.
func waitForRemoval(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("temporary recording %s was not removed", path)
}

func waitForNotification(t *testing.T, notifications <-chan string, want string) string {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-notifications:
			if got == want {
				return got
			}
		case <-deadline:
			t.Fatalf("notification %q not received", want)
		}
	}
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon socket was not created")
}

// autoRecording ends by itself once release is called, standing in for a
// StreamSession whose endpointer decided the speaker stopped.
type autoRecording struct {
	path      string
	done      chan struct{}
	cancelled chan struct{}
}

func newAutoRecording(path string) *autoRecording {
	return &autoRecording{path: path, done: make(chan struct{}), cancelled: make(chan struct{}, 1)}
}

func (a *autoRecording) Stop(context.Context) (string, error) { return a.path, nil }
func (a *autoRecording) Cancel()                              { a.cancelled <- struct{}{} }
func (a *autoRecording) Done() <-chan struct{}                { return a.done }
func (a *autoRecording) release()                             { close(a.done) }

func TestServerAutoStopDeliversWithoutSecondToggle(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "recording.wav")
	if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "lkj.sock")
	delivered := make(chan string, 1)
	recording := newAutoRecording(wav)
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "auto pasted"},
		Sink:        fakeSink{text: delivered},
		StartRecording: func(context.Context, string) (Recording, error) {
			return recording, nil
		},
		Notify: func(string, string) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	response, err := Send(context.Background(), socket, "toggle")
	if err != nil {
		t.Fatal(err)
	}
	if response.State != "recording" {
		t.Fatalf("start state = %q, want recording", response.State)
	}

	// No second toggle: the endpointer ending the utterance is what delivers.
	recording.release()
	select {
	case got := <-delivered:
		if got != "auto pasted" {
			t.Fatalf("delivered = %q, want %q", got, "auto pasted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("auto-stopped utterance was never delivered")
	}
	waitForState(t, socket, "idle")

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestServerAutoStopLosesRaceToCancel(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "recording.wav")
	if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "lkj.sock")
	delivered := make(chan string, 1)
	recording := newAutoRecording(wav)
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "should not arrive"},
		Sink:        fakeSink{text: delivered},
		StartRecording: func(context.Context, string) (Recording, error) {
			return recording, nil
		},
		Notify: func(string, string) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	if _, err := Send(context.Background(), socket, "toggle"); err != nil {
		t.Fatal(err)
	}
	if _, err := Send(context.Background(), socket, "cancel"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recording.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not reach the recording")
	}

	// A late auto-stop must not resurrect a cancelled utterance.
	recording.release()
	select {
	case got := <-delivered:
		t.Fatalf("cancelled utterance was delivered: %q", got)
	case <-time.After(300 * time.Millisecond):
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func waitForState(t *testing.T, socket, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		response, err := Send(context.Background(), socket, "status")
		if err == nil && response.State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("daemon never reached state %q", want)
}

// slowSink stands in for eitype, which takes seconds to type an utterance.
type slowSink struct {
	delay time.Duration
	text  chan string
}

func (s slowSink) Send(_ context.Context, text string) error {
	time.Sleep(s.delay)
	s.text <- text
	return nil
}

func TestServerAcceptsNewUtteranceWhileDelivering(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "lkj.sock")
	delivered := make(chan string, 4)

	var mu sync.Mutex
	var recordings []*autoRecording
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "spoken"},
		Sink:        slowSink{delay: 400 * time.Millisecond, text: delivered},
		StartRecording: func(context.Context, string) (Recording, error) {
			wav := filepath.Join(dir, fmt.Sprintf("rec-%d.wav", len(recordings)))
			if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
				return nil, err
			}
			r := newAutoRecording(wav)
			mu.Lock()
			recordings = append(recordings, r)
			mu.Unlock()
			return r, nil
		},
		Notify: func(string, string) {},
		Logf:   func(string, ...any) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	if _, err := Send(context.Background(), socket, "toggle"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	first := recordings[0]
	mu.Unlock()
	first.release()

	// The first transcript is now being typed, which takes far longer than a
	// person waits before speaking again. The daemon must be ready anyway.
	waitForState(t, socket, "idle")
	response, err := Send(context.Background(), socket, "toggle")
	if err != nil {
		t.Fatal(err)
	}
	if response.State != "recording" {
		t.Fatalf("second toggle was refused while delivering: %#v", response)
	}
	mu.Lock()
	second := recordings[1]
	mu.Unlock()
	second.release()

	for i := 0; i < 2; i++ {
		select {
		case <-delivered:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of 2 utterances were delivered", i)
		}
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestServerShutdownRemovesQueuedRecordings(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "lkj.sock")
	delivered := make(chan string, 4)

	var mu sync.Mutex
	var recordings []*autoRecording
	var wavs []string
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "spoken"},
		// Slow enough that the second utterance is still queued when the
		// daemon is told to stop.
		Sink:   slowSink{delay: 500 * time.Millisecond, text: delivered},
		Notify: func(string, string) {},
		Logf:   func(string, ...any) {},
	}
	server.StartRecording = func(context.Context, string) (Recording, error) {
		wav := filepath.Join(dir, fmt.Sprintf("rec-%d.wav", len(recordings)))
		if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
			return nil, err
		}
		r := newAutoRecording(wav)
		mu.Lock()
		recordings = append(recordings, r)
		wavs = append(wavs, wav)
		mu.Unlock()
		return r, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	for i := 0; i < 2; i++ {
		if _, err := Send(context.Background(), socket, "toggle"); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		recording := recordings[i]
		mu.Unlock()
		recording.release()
		waitForState(t, socket, "idle")
	}

	// Stop while the second utterance is still waiting in the queue.
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	allWAVs := append([]string(nil), wavs...)
	mu.Unlock()
	for _, wav := range allWAVs {
		waitForRemoval(t, wav)
	}
}

type delayedStopRecording struct {
	path        string
	stopStarted chan struct{}
	release     chan struct{}
}

func (r *delayedStopRecording) Stop(context.Context) (string, error) {
	close(r.stopStarted)
	<-r.release
	return r.path, nil
}

func (*delayedStopRecording) Cancel() {}

func TestServerShutdownWaitsForLateRecordingCleanup(t *testing.T) {
	dir := t.TempDir()
	wav := filepath.Join(dir, "recording.wav")
	if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	recording := &delayedStopRecording{
		path:        wav,
		stopStarted: make(chan struct{}),
		release:     make(chan struct{}),
	}
	socket := filepath.Join(dir, "lkj.sock")
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "unused"},
		Sink:        fakeSink{text: make(chan string, 1)},
		StartRecording: func(context.Context, string) (Recording, error) {
			return recording, nil
		},
		Notify: func(string, string) {},
		Logf:   func(string, ...any) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	if _, err := Send(context.Background(), socket, "toggle"); err != nil {
		t.Fatal(err)
	}
	stopResponse := make(chan error, 1)
	go func() {
		_, err := Send(context.Background(), socket, "toggle")
		stopResponse <- err
	}()
	<-recording.stopStarted

	cancel()
	close(recording.release)
	if err := <-stopResponse; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitForRemoval(t, wav)
}

func TestServerKeepsTranscriptsOutOfTheLogByDefault(t *testing.T) {
	secret := "my banking password is hunter2"
	for _, logTranscripts := range []bool{false, true} {
		dir := t.TempDir()
		wav := filepath.Join(dir, "recording.wav")
		if err := os.WriteFile(wav, []byte("wav"), 0o600); err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(dir, "lkj.sock")
		delivered := make(chan string, 1)
		var mu sync.Mutex
		var logged strings.Builder
		server := &Server{
			Socket:      socket,
			Transcriber: fakeTranscriber{text: secret},
			Sink:        fakeSink{text: delivered},
			StartRecording: func(context.Context, string) (Recording, error) {
				return &fakeRecording{path: wav}, nil
			},
			Notify:         func(string, string) {},
			LogTranscripts: logTranscripts,
			Logf: func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintf(&logged, format+"\n", args...)
			},
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- server.Serve(ctx) }()
		waitForSocket(t, socket)

		if _, err := Send(context.Background(), socket, "toggle"); err != nil {
			t.Fatal(err)
		}
		if _, err := Send(context.Background(), socket, "toggle"); err != nil {
			t.Fatal(err)
		}
		<-delivered
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		text := logged.String()
		mu.Unlock()
		if got := strings.Contains(text, secret); got != logTranscripts {
			t.Errorf("LogTranscripts=%v: transcript in log = %v, want %v\nlog: %s",
				logTranscripts, got, logTranscripts, text)
		}
		if !logTranscripts && !strings.Contains(text, "characters") {
			t.Errorf("default log should still record the transcript length; got: %s", text)
		}
	}
}

func TestServerRejectsOversizedCommand(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "lkj.sock")
	server := &Server{
		Socket:      socket,
		Transcriber: fakeTranscriber{text: "unused"},
		Sink:        fakeSink{text: make(chan string, 1)},
		StartRecording: func(context.Context, string) (Recording, error) {
			return &fakeRecording{}, nil
		},
		Notify: func(string, string) {},
		Logf:   func(string, ...any) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	waitForSocket(t, socket)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// A client that never sends a newline must not be able to grow the
	// daemon's buffer indefinitely.
	if _, err := conn.Write([]byte(strings.Repeat("a", 4096))); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var response Response
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Error == "" {
		t.Fatalf("oversized command was accepted: %#v", response)
	}

	// The daemon is still usable afterwards.
	if _, err := Send(context.Background(), socket, "status"); err != nil {
		t.Fatalf("daemon stopped serving after an oversized command: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

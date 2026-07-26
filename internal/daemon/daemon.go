package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zo-ll/lkj/internal/audio"
	"github.com/zo-ll/lkj/internal/output"
	"github.com/zo-ll/lkj/internal/stt"
)

type Recording interface {
	Stop(context.Context) (string, error)
	Cancel()
}

// AutoStopper is a Recording that ends by itself when the speaker stops. The
// daemon watches Done and runs the same finish path a second toggle would,
// so the transcript reaches the sink without another keypress.
type AutoStopper interface {
	Recording
	Done() <-chan struct{}
}

type StartRecording func(context.Context, string) (Recording, error)
type Notify func(summary, body string)

// Logf records what the daemon did. Notifications are transient and easy to
// miss, so every state change and failure is also written to the daemon log,
// which is the only record left once a notification disappears.
type Logf func(format string, args ...any)

type Response struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Text    string `json:"text,omitempty"`
	Error   string `json:"error,omitempty"`
}

type Server struct {
	Socket         string
	Device         string
	Transcriber    stt.Transcriber
	Sink           output.Sink
	StartRecording StartRecording
	Notify         Notify
	Logf           Logf
	// LogTranscripts writes the text of every utterance to the log. Off by
	// default: the log has no expiry, so this records everything ever
	// dictated, including anything spoken into a password field.
	LogTranscripts bool

	deliveries   chan string
	deliveryDone chan struct{}
	deliveryMu   sync.Mutex
	stopping     bool
	handleWG     sync.WaitGroup
	finishWG     sync.WaitGroup

	mu       sync.Mutex
	state    string
	session  Recording
	listener net.Listener
	cancel   context.CancelFunc
}

func DefaultSocket() string {
	if path := os.Getenv("LKJ_SOCKET"); path != "" {
		return path
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "lkj.sock")
	}
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "lkj", "lkj.sock")
}

func (s *Server) Serve(ctx context.Context) error {
	if s.Socket == "" {
		s.Socket = DefaultSocket()
	}
	if s.Transcriber == nil || s.Sink == nil {
		return errors.New("daemon requires a transcriber and sink")
	}
	if s.StartRecording == nil {
		s.StartRecording = func(ctx context.Context, device string) (Recording, error) {
			return audio.Start(ctx, device)
		}
	}
	if err := os.MkdirAll(filepath.Dir(s.Socket), 0o700); err != nil {
		return err
	}
	if err := removeStaleSocket(s.Socket); err != nil {
		return err
	}
	listener, err := net.Listen("unix", s.Socket)
	if err != nil {
		return err
	}
	if err := os.Chmod(s.Socket, 0o600); err != nil {
		listener.Close()
		return err
	}
	defer os.Remove(s.Socket)
	defer listener.Close()
	ctx, s.cancel = context.WithCancel(ctx)
	s.listener = listener
	s.state = "idle"
	s.deliveries = make(chan string, 8)
	s.deliveryDone = make(chan struct{})
	s.stopping = false
	go s.deliverLoop(ctx)
	s.notify("lkj ready", "Press your toggle shortcut to start recording")
	go func() {
		<-ctx.Done()
		listener.Close()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.cancelRecording()
				// A command may already be finishing a recording. Let it hand
				// the path to queueDelivery (which removes it once stopping)
				// before the process returns.
				s.handleWG.Wait()
				s.finishWG.Wait()
				<-s.deliveryDone
				return nil
			}
			return err
		}
		s.handleWG.Add(1)
		go func() {
			defer s.handleWG.Done()
			s.handle(ctx, conn)
		}()
	}
}

// maxCommandBytes bounds a control command. Every command is a single short
// word, so anything larger is a client holding a goroutine and growing a
// buffer for as long as the deadline allows.
const maxCommandBytes = 256

// commandDeadline is how long a client has to send its command. The socket is
// 0600, so this is about robustness rather than a hostile network.
const commandDeadline = 5 * time.Second

func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(commandDeadline))
	reader := bufio.NewReader(io.LimitReader(conn, maxCommandBytes))
	command, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		writeResponse(conn, Response{State: s.currentState(), Error: err.Error()})
		return
	}
	if len(command) >= maxCommandBytes {
		writeResponse(conn, Response{State: s.currentState(), Error: "command too long"})
		return
	}
	// Recording and delivery take much longer than reading a word.
	_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	command = strings.TrimSpace(command)
	if command == "" {
		writeResponse(conn, Response{State: s.currentState(), Error: "empty daemon command"})
		return
	}
	var response Response
	switch command {
	case "toggle":
		response = s.toggle(ctx)
	case "status":
		response = Response{State: s.currentState()}
	case "stop":
		response = Response{State: "stopping", Message: "daemon stopping"}
		s.notify("lkj stopped", "Voice recording daemon stopped")
		defer s.cancel()
	case "cancel":
		response = s.cancelRecording()
	default:
		response = Response{State: s.currentState(), Error: fmt.Sprintf("unknown daemon command %q", command)}
	}
	writeResponse(conn, response)
}

func (s *Server) toggle(ctx context.Context) Response {
	s.mu.Lock()
	switch s.state {
	case "idle":
		session, err := s.StartRecording(ctx, s.Device)
		if err != nil {
			s.mu.Unlock()
			s.notify("lkj error", err.Error())
			return Response{State: "idle", Error: err.Error()}
		}
		s.session = session
		s.state = "recording"
		s.mu.Unlock()
		if auto, ok := session.(AutoStopper); ok {
			s.finishWG.Add(1)
			go func() {
				defer s.finishWG.Done()
				s.watchAutoStop(ctx, session, auto.Done())
			}()
			s.notify("Recording", "Stop talking when you are done")
			return Response{State: "recording", Message: "recording started; stops when you stop talking"}
		}
		s.notify("Recording", "Press the toggle shortcut again to stop")
		return Response{State: "recording", Message: "recording started"}
	case "recording":
		session := s.session
		s.session = nil
		s.state = "transcribing"
		s.mu.Unlock()
		s.closeAndQueue(ctx, session)
		return Response{State: "idle", Message: "utterance delivered when ready"}
	default:
		state := s.state
		s.mu.Unlock()
		s.logf("toggle ignored: daemon is %s", state)
		return Response{State: state, Message: "busy"}
	}
}

// watchAutoStop finishes an utterance that ended on its own. A manual toggle
// or cancel may win the race, which is why the session is re-checked under the
// lock before claiming it.
func (s *Server) watchAutoStop(ctx context.Context, session Recording, done <-chan struct{}) {
	select {
	case <-done:
	case <-ctx.Done():
		return
	}
	s.mu.Lock()
	if s.state != "recording" || s.session != session {
		s.mu.Unlock()
		return
	}
	s.session = nil
	s.state = "transcribing"
	s.mu.Unlock()
	s.closeAndQueue(ctx, session)
}

// closeAndQueue ends an utterance and hands it to the delivery queue. Both the
// endpointer finishing on its own and the user pressing the shortcut land here,
// so neither one leaves the daemon busy while a transcript is being typed.
func (s *Server) closeAndQueue(ctx context.Context, session Recording) {
	stopCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	path, err := session.Stop(stopCtx)
	cancel()
	// Back to idle before the transcript is delivered, not after. Transcribing
	// and typing an utterance takes seconds, and a toggle pressed during that
	// window used to be rejected as busy, silently losing whatever was said
	// next. Delivery continues on its own queue, in order.
	s.setIdle()
	if err != nil {
		s.logf("recording failed: %v", err)
		s.notify("lkj error", err.Error())
		return
	}
	s.notify("Transcribing", "Converting speech to text")
	s.queueDelivery(path)
}

// deliverLoop transcribes and sends queued utterances one at a time, so
// transcripts reach the sink in the order they were spoken.
func (s *Server) deliverLoop(ctx context.Context) {
	defer close(s.deliveryDone)
	for {
		select {
		case <-ctx.Done():
			s.stopDeliveries()
			return
		case path := <-s.deliveries:
			s.deliverOne(ctx, path)
		}
	}
}

// queueDelivery transfers ownership of path to the delivery loop. The mutex
// closes the race between a recording finishing and daemon shutdown: once
// stopping is set, no producer can enqueue behind the shutdown drain.
func (s *Server) queueDelivery(path string) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if s.stopping {
		os.Remove(path)
		return
	}
	select {
	case s.deliveries <- path:
	default:
		os.Remove(path)
		s.logf("delivery queue is full; dropped an utterance")
		s.notify("lkj error", "Too many utterances waiting to be delivered")
	}
}

// stopDeliveries prevents later enqueues and removes recordings that will
// never be delivered. It runs on the delivery goroutine after any in-flight
// delivery has observed cancellation and removed its recording.
func (s *Server) stopDeliveries() {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	s.stopping = true
	for {
		select {
		case path := <-s.deliveries:
			os.Remove(path)
		default:
			return
		}
	}
}

func (s *Server) deliverOne(ctx context.Context, path string) {
	defer os.Remove(path)
	started := time.Now()
	text, err := s.Transcriber.Transcribe(ctx, path)
	if err != nil {
		s.logf("transcription failed: %v", err)
		s.notify("lkj error", err.Error())
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		s.notify("No speech detected", "No output was sent")
		return
	}
	s.logf("transcribed %s in %s; sending to sink", s.describe(text), time.Since(started).Round(time.Millisecond))
	if err := s.Sink.Send(ctx, text); err != nil {
		s.logf("sink failed: %v", err)
		s.notify("lkj error", err.Error())
		return
	}
	s.logf("delivered in %s total", time.Since(started).Round(time.Millisecond))
	s.notify("Transcript delivered", "Your voice input is ready")
}

func (s *Server) cancelRecording() Response {
	s.mu.Lock()
	if s.state != "recording" || s.session == nil {
		state := s.state
		s.mu.Unlock()
		return Response{State: state, Message: "nothing to cancel"}
	}
	session := s.session
	s.session = nil
	s.state = "idle"
	s.mu.Unlock()
	session.Cancel()
	s.notify("Recording cancelled", "No output was sent")
	return Response{State: "idle", Message: "recording cancelled"}
}

func (s *Server) notify(summary, body string) {
	if s.Notify != nil {
		s.Notify(summary, body)
	}
	s.logf("%s: %s", summary, body)
}

// describe renders a transcript for the log. Length alone is enough to follow
// what the daemon did; the words themselves are the user's private speech.
func (s *Server) describe(text string) string {
	if s.LogTranscripts {
		return fmt.Sprintf("%q", text)
	}
	return fmt.Sprintf("%d characters", len([]rune(text)))
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (s *Server) setIdle() {
	s.mu.Lock()
	s.state = "idle"
	s.mu.Unlock()
}

func (s *Server) currentState() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == "" {
		return "starting"
	}
	return s.state
}

func Send(ctx context.Context, socket, command string) (Response, error) {
	if socket == "" {
		socket = DefaultSocket()
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return Response{}, fmt.Errorf("connect to lkj daemon at %s: %w", socket, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := fmt.Fprintln(conn, command); err != nil {
		return Response{}, err
	}
	var response Response
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		return Response{}, err
	}
	return response, nil
}

func writeResponse(conn net.Conn, response Response) {
	_ = json.NewEncoder(conn).Encode(response)
}

func removeStaleSocket(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("lkj daemon is already listening at %s", path)
	}
	return os.Remove(path)
}

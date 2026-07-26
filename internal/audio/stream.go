package audio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
)

const (
	// prerollMS of audio is kept from before onset. Onset detection is
	// inherently late, so without preroll the first word gets clipped.
	prerollMS = 300
	// tailMS of audio is kept after speech stops, so the last word survives.
	// The rest of the trailing silence is discarded.
	tailMS = 250
)

// vadPollMS is how often the Silero detector re-examines the utterance. Each
// call costs tens of milliseconds, so a few times a second is affordable and
// bounds how late an endpoint can be noticed.
const vadPollMS = 250

// StreamOptions configures a StreamSession.
type StreamOptions struct {
	Device   string
	Endpoint EndpointParams
	// VAD, when set, decides speech with Silero instead of frame energy.
	VAD *SileroVAD
}

// StreamSession records one utterance and ends it by itself when the speaker
// stops. Unlike Session, which lets the recorder write a WAV directly, this
// reads raw PCM so an Endpointer can watch the audio as it arrives.
//
// Done fires when speech ended; Stop then returns the cut WAV. Stop may also
// be called earlier to end the utterance by hand, which keeps the manual
// toggle working while auto-stop is enabled.
type StreamSession struct {
	tool       string
	sampleRate int
	cmd        *exec.Cmd
	stderr     bytes.Buffer

	stopReq  chan struct{}
	stopOnce sync.Once
	done     chan struct{}
	result   chan streamResult
}

type streamResult struct {
	path string
	err  error
}

// StartStream begins recording and endpointing microphone audio.
func StartStream(ctx context.Context, opts StreamOptions) (*StreamSession, error) {
	params := opts.Endpoint.withDefaults()
	rec, err := findRawRecorder(runtime.GOOS, opts.Device, params.SampleRate, exec.LookPath)
	if err != nil {
		return nil, err
	}

	s := newStreamSession(rec.Name, params)
	s.cmd = exec.CommandContext(ctx, rec.Name, rec.Args...)
	s.cmd.Stderr = &s.stderr
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := s.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start audio recording with %s: %w", rec.Name, err)
	}
	if opts.VAD != nil {
		go s.readWithVAD(stdout, params, *opts.VAD)
	} else {
		go s.read(stdout, params)
	}
	return s, nil
}

// reap waits for the recorder to exit. Without this the daemon accumulates one
// zombie per utterance, because killing a process does not release it until
// its parent collects the status.
func (s *StreamSession) reap() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Wait()
	}
}

func newStreamSession(tool string, params EndpointParams) *StreamSession {
	return &StreamSession{
		tool:       tool,
		sampleRate: params.SampleRate,
		stopReq:    make(chan struct{}),
		done:       make(chan struct{}),
		result:     make(chan streamResult, 1),
	}
}

// Done is closed once the endpointer has decided the utterance is over.
func (s *StreamSession) Done() <-chan struct{} { return s.done }

// Stop ends the utterance and returns the temporary WAV path. The caller owns
// the file and must remove it once transcription is complete.
func (s *StreamSession) Stop(ctx context.Context) (string, error) {
	s.stopOnce.Do(func() { close(s.stopReq) })
	select {
	case res := <-s.result:
		if res.err != nil {
			return "", res.err
		}
		return res.path, nil
	case <-ctx.Done():
		// The reader may still be writing the WAV. Nobody is left to claim it,
		// so collect it in the background and delete it rather than leaving a
		// recording of the user's voice in the temporary directory.
		s.kill()
		go s.discardResult()
		return "", ctx.Err()
	}
}

// Cancel ends the utterance and discards its audio.
func (s *StreamSession) Cancel() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopReq) })
	s.kill()
	// Wait for the reader before looking for a file to delete. A non-blocking
	// check races it: the reader publishes the WAV a moment later and the
	// recording is left behind.
	select {
	case <-s.done:
		s.discardResult()
	case <-time.After(cancelGrace):
		go s.discardResult()
	}
}

// cancelGrace bounds how long Cancel waits for the reader to finish before
// handing the cleanup to a background goroutine.
const cancelGrace = 5 * time.Second

// discardResult claims whatever the reader produced and removes it.
func (s *StreamSession) discardResult() {
	<-s.done
	select {
	case res := <-s.result:
		if res.path != "" {
			os.Remove(res.path)
		}
	default:
	}
}

func (s *StreamSession) kill() {
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}

// read owns the sample buffer for the life of the session. Every other method
// talks to it over channels, so no lock guards the audio.
func (s *StreamSession) read(stdout io.ReadCloser, params EndpointParams) {
	defer s.reap()
	defer s.kill()

	endpointer := NewEndpointer(params)
	frameSamples := params.FrameSamples()
	raw := make([]byte, frameSamples*2)
	reader := bufio.NewReaderSize(stdout, len(raw)*8)
	frame := make([]int16, frameSamples)
	var pcm []int16

	for {
		select {
		case <-s.stopReq:
			s.deliver(pcm, 0, len(pcm))
			return
		default:
		}

		if _, err := io.ReadFull(reader, raw); err != nil {
			// A manual Stop kills the recorder, so a read error here can just
			// mean the stop arrived mid-frame.
			select {
			case <-s.stopReq:
				s.deliver(pcm, 0, len(pcm))
			default:
				s.fail(err)
			}
			return
		}
		for i := range frame {
			frame[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
		}
		pcm = append(pcm, frame...)

		obs := endpointer.Push(frame)
		// pcm always ends at obs.ElapsedMS, so the endpointer's timeline maps
		// onto the buffer without any extra bookkeeping.
		baseMS := obs.ElapsedMS - samplesToMS(len(pcm), params.SampleRate)

		switch {
		case obs.Fired:
			start := msToSamples(obs.OnsetAtMS-prerollMS-baseMS, params.SampleRate)
			end := msToSamples(endpointer.EndOffsetMS()+tailMS-baseMS, params.SampleRate)
			s.deliver(pcm, start, end)
			return
		case obs.Rearmed, obs.Phase == Armed:
			// Nothing worth keeping beyond the preroll while no utterance is
			// open, so the buffer cannot grow without bound waiting for speech.
			// The onset window has to survive too: onset is only confirmed
			// OnsetMS after speech began, so trimming to the preroll alone
			// would eat into the very audio the preroll exists to protect.
			keep := msToSamples(prerollMS+params.OnsetMS, params.SampleRate)
			if len(pcm) > keep {
				pcm = append(pcm[:0], pcm[len(pcm)-keep:]...)
			}
		}
	}
}

// readWithVAD endpoints from Silero speech segments instead of frame energy.
// Segments arrive as absolute bounds within the buffer, so the cut needs none
// of the timeline arithmetic the energy path carries.
func (s *StreamSession) readWithVAD(stdout io.ReadCloser, params EndpointParams, vad SileroVAD) {
	defer s.reap()
	defer s.kill()

	frameSamples := params.FrameSamples()
	raw := make([]byte, frameSamples*2)
	reader := bufio.NewReaderSize(stdout, len(raw)*8)
	frame := make([]int16, frameSamples)
	var pcm []int16

	pollEvery := msToSamples(vadPollMS, params.SampleRate)
	nextPoll := pollEvery
	ctx := context.Background()

	for {
		select {
		case <-s.stopReq:
			s.deliver(pcm, 0, len(pcm))
			return
		default:
		}

		if _, err := io.ReadFull(reader, raw); err != nil {
			select {
			case <-s.stopReq:
				s.deliver(pcm, 0, len(pcm))
			default:
				s.fail(err)
			}
			return
		}
		for i := range frame {
			frame[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
		}
		pcm = append(pcm, frame...)
		if len(pcm) < nextPoll {
			continue
		}
		nextPoll = len(pcm) + pollEvery

		bufferMS := samplesToMS(len(pcm), params.SampleRate)
		segments, err := vad.Segments(ctx, pcm, params.SampleRate)
		if err != nil {
			s.fail(err)
			return
		}
		decision := decideFromSegments(segments, bufferMS, params)

		if decision.Done {
			if !decision.Speaking {
				s.fail(fmt.Errorf("record audio with %s: no speech detected", s.tool))
				return
			}
			start := msToSamples(decision.OnsetMS-prerollMS, params.SampleRate)
			end := msToSamples(decision.LastSpeechEndMS+tailMS, params.SampleRate)
			s.deliver(pcm, start, end)
			return
		}
		if !decision.Speaking {
			// Nothing said yet, so keep only enough audio that the first word
			// survives once speech does start.
			keep := msToSamples(prerollMS+params.OnsetMS, params.SampleRate)
			if len(pcm) > keep {
				pcm = append(pcm[:0], pcm[len(pcm)-keep:]...)
				nextPoll = len(pcm) + pollEvery
			}
		}
	}
}

func (s *StreamSession) deliver(pcm []int16, start, end int) {
	if start < 0 {
		start = 0
	}
	if end > len(pcm) {
		end = len(pcm)
	}
	if start >= end {
		s.fail(fmt.Errorf("record audio with %s: no audio captured", s.tool))
		return
	}
	path, err := writeWAV(pcm[start:end], s.sampleRate)
	if err != nil {
		s.fail(err)
		return
	}
	s.result <- streamResult{path: path}
	close(s.done)
}

func (s *StreamSession) fail(err error) {
	message := s.stderr.String()
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		err = fmt.Errorf("audio recorder stopped unexpectedly")
	}
	if message != "" {
		err = fmt.Errorf("%w: %s", err, message)
	}
	s.result <- streamResult{err: err}
	close(s.done)
}

// AutoStopRecorder records a single utterance through the pipeline's Source
// interface, ending when the speaker stops.
type AutoStopRecorder struct {
	Device   string
	Endpoint EndpointParams
	VAD      *SileroVAD
}

func (AutoStopRecorder) RemoveWAV(path string) error { return os.Remove(path) }

func (r AutoStopRecorder) WAV(ctx context.Context) (string, error) {
	session, err := StartStream(ctx, StreamOptions{Device: r.Device, Endpoint: r.Endpoint, VAD: r.VAD})
	if err != nil {
		return "", err
	}
	select {
	case <-session.Done():
	case <-ctx.Done():
		session.Cancel()
		return "", ctx.Err()
	}
	return session.Stop(ctx)
}

func writeWAV(samples []int16, sampleRate int) (string, error) {
	file, err := os.CreateTemp("", "lkj-*.wav")
	if err != nil {
		return "", err
	}
	path := file.Name()
	dataLen := len(samples) * 2
	writer := bufio.NewWriter(file)
	fields := []any{
		[]byte("RIFF"), uint32(36 + dataLen), []byte("WAVEfmt "),
		uint32(16), uint16(1), uint16(1), uint32(sampleRate),
		uint32(sampleRate * 2), uint16(2), uint16(16),
		[]byte("data"), uint32(dataLen),
	}
	write := func(field any) error {
		if raw, ok := field.([]byte); ok {
			_, err := writer.Write(raw)
			return err
		}
		return binary.Write(writer, binary.LittleEndian, field)
	}
	for _, field := range append(fields, samples) {
		if err := write(field); err != nil {
			file.Close()
			os.Remove(path)
			return "", err
		}
	}
	if err := writer.Flush(); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func msToSamples(ms, sampleRate int) int { return ms * sampleRate / 1000 }
func samplesToMS(n, sampleRate int) int  { return n * 1000 / sampleRate }

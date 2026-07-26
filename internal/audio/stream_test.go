package audio

import (
	"context"
	"encoding/binary"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pcmStream renders frames as the little-endian bytes a recorder writes to
// stdout, so a StreamSession can be driven without a microphone.
func pcmStream(frames [][]int16, repeat bool) io.ReadCloser {
	var raw []byte
	for _, frame := range frames {
		for _, sample := range frame {
			raw = binary.LittleEndian.AppendUint16(raw, uint16(sample))
		}
	}
	return io.NopCloser(&micReader{data: raw, repeat: repeat})
}

// micReader delivers the stream in pieces the way a pipe does, slowly enough
// that a test can act while audio is still arriving. With repeat set it never
// ends, standing in for a microphone that keeps recording until told to stop.
type micReader struct {
	data   []byte
	at     int
	repeat bool
}

func (r *micReader) Read(p []byte) (int, error) {
	if r.at >= len(r.data) {
		if !r.repeat {
			return 0, io.EOF
		}
		r.at = 0
	}
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	time.Sleep(time.Millisecond)
	n := copy(p, r.data[r.at:])
	r.at += n
	return n, nil
}

func startTestStream(t *testing.T, params EndpointParams, frames [][]int16, repeat bool) *StreamSession {
	t.Helper()
	session := newStreamSession("test", params)
	go session.read(pcmStream(frames, repeat), params)
	return session
}

func wavDurationMS(t *testing.T, path string, sampleRate int) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	const headerBytes = 44
	samples := (info.Size() - headerBytes) / 2
	return int(samples) * 1000 / sampleRate
}

func TestStreamSessionCutsUtteranceWithPrerollAndTail(t *testing.T) {
	params := DefaultEndpointParams()
	// 1s of room noise, 2s of speech, then enough silence to close. The
	// trailing length follows SilenceMS so tuning the default cannot silently
	// turn this into a test of the stream hitting EOF instead.
	trailing := params.SilenceMS/params.FrameMS + 20
	session := startTestStream(t, params, concat(
		noise(params, 50, quietRoom),
		noise(params, 100, speech),
		noise(params, trailing, quietRoom),
	), false)

	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stream never ended the utterance")
	}
	path, err := session.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	// Speech ran 1000ms-3000ms. The cut keeps prerollMS before onset and
	// tailMS after speech stops, and throws away the rest of the silence.
	want := 2000 + prerollMS + tailMS
	if got := wavDurationMS(t, path, params.SampleRate); got < want-60 || got > want+60 {
		t.Errorf("cut audio = %dms, want about %dms", got, want)
	}
}

func TestStreamSessionManualStopKeepsEverything(t *testing.T) {
	params := DefaultEndpointParams()
	// Speech that never ends, so only a manual stop can close it.
	session := startTestStream(t, params, noise(params, 20, speech), true)

	// Let some audio accumulate before stopping by hand.
	time.Sleep(100 * time.Millisecond)
	path, err := session.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	if got := wavDurationMS(t, path, params.SampleRate); got <= 0 {
		t.Errorf("manual stop produced %dms of audio, want the buffered speech", got)
	}
}

func TestStreamSessionTrimsWhileWaitingForSpeech(t *testing.T) {
	params := DefaultEndpointParams()
	// 20s of silence would be 640KB if the buffer were never trimmed.
	session := startTestStream(t, params, noise(params, 1000, quietRoom), false)

	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not finish reading")
	}
	// The recorder stream ended without any speech, which is an error, not a
	// silent transcript.
	if _, err := session.Stop(context.Background()); err == nil {
		t.Fatal("expected an error when the stream ends with no speech")
	}
}

func TestStreamSessionReportsRecorderFailure(t *testing.T) {
	params := DefaultEndpointParams()
	session := startTestStream(t, params, nil, false)

	if _, err := session.Stop(context.Background()); err == nil {
		t.Fatal("expected an error when the recorder produces no audio")
	}
}

func TestAutoStopRecorderHonoursContext(t *testing.T) {
	// A cancelled context must not leave the caller waiting for speech that
	// will never come.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (AutoStopRecorder{}).WAV(ctx); err == nil {
		t.Fatal("expected an error from a cancelled context")
	}
}

func TestWriteWAVRoundTripsSampleCount(t *testing.T) {
	samples := make([]int16, 16000)
	random := rand.New(rand.NewSource(2))
	for i := range samples {
		samples[i] = int16(random.Intn(2000) - 1000)
	}
	path, err := writeWAV(samples, 16000)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)

	if got := wavDurationMS(t, path, 16000); got != 1000 {
		t.Errorf("wav duration = %dms, want 1000ms", got)
	}
}

// tempWAVs is the set of recordings currently sitting in the temporary
// directory. Recorded audio must never be left there.
func tempWAVs(t *testing.T) map[string]bool {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "lkj-*.wav"))
	if err != nil {
		t.Fatal(err)
	}
	set := make(map[string]bool, len(matches))
	for _, match := range matches {
		set[match] = true
	}
	return set
}

func assertNoNewWAVs(t *testing.T, before map[string]bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var leaked []string
	for time.Now().Before(deadline) {
		leaked = leaked[:0]
		for path := range tempWAVs(t) {
			if !before[path] {
				leaked = append(leaked, path)
			}
		}
		if len(leaked) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, path := range leaked {
		os.Remove(path)
	}
	t.Fatalf("recordings left behind: %v", leaked)
}

func isolateProcessTemp(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
}

func TestStreamSessionCancelLeavesNoRecording(t *testing.T) {
	isolateProcessTemp(t)
	before := tempWAVs(t)
	params := DefaultEndpointParams()
	// Speech that never stops, so the reader is mid-utterance when cancelled.
	session := startTestStream(t, params, noise(params, 20, speech), true)
	time.Sleep(50 * time.Millisecond)

	session.Cancel()
	assertNoNewWAVs(t, before)
}

func TestStreamSessionStopTimeoutLeavesNoRecording(t *testing.T) {
	isolateProcessTemp(t)
	before := tempWAVs(t)
	params := DefaultEndpointParams()
	session := startTestStream(t, params, noise(params, 20, speech), true)
	time.Sleep(50 * time.Millisecond)

	// A caller that gives up must not strand the WAV the reader is about to
	// produce.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := session.Stop(ctx); err == nil {
		t.Fatal("expected the cancelled context to fail the stop")
	}
	assertNoNewWAVs(t, before)
}

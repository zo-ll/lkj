package audio

import (
	"math/rand"
	"testing"
)

// noise builds count frames of uniform noise at the given amplitude, which is
// a good enough stand-in for speech: the endpointer only ever looks at frame
// energy, never at spectral content.
func noise(params EndpointParams, count int, amplitude float64) [][]int16 {
	random := rand.New(rand.NewSource(1))
	frames := make([][]int16, count)
	for i := range frames {
		frame := make([]int16, params.FrameSamples())
		for j := range frame {
			frame[j] = int16(amplitude * 32768 * (random.Float64()*2 - 1))
		}
		frames[i] = frame
	}
	return frames
}

func concat(parts ...[][]int16) [][]int16 {
	var all [][]int16
	for _, part := range parts {
		all = append(all, part...)
	}
	return all
}

const (
	quietRoom = 0.0015 // about -57 dBFS
	loudRoom  = 0.010  // about -45 dBFS
	speech    = 0.12   // about -21 dBFS
)

// silenceFrames is enough quiet to close an utterance, with margin.
func silenceFrames(p EndpointParams) int { return p.SilenceMS/p.FrameMS + 20 }

// pushAll returns the observation that closed the utterance, or the last one
// if it never closed.
func pushAll(e *Endpointer, frames [][]int16) Observation {
	var obs Observation
	for _, frame := range frames {
		obs = e.Push(frame)
		if obs.Fired {
			return obs
		}
	}
	return obs
}

func TestEndpointerClosesAfterSilence(t *testing.T) {
	params := DefaultEndpointParams()
	endpointer := NewEndpointer(params)
	// 1s of room noise, 2s of speech, then silence.
	obs := pushAll(endpointer, concat(
		noise(params, 50, quietRoom),
		noise(params, 100, speech),
		noise(params, silenceFrames(params), quietRoom),
	))

	if !obs.Fired {
		t.Fatalf("endpointer did not close, phase %s", obs.Phase)
	}
	if obs.SpeechMS != 2000 {
		t.Errorf("speech duration = %dms, want 2000ms", obs.SpeechMS)
	}
	// Speech ran from 1000ms to 3000ms, so the cut point is the end of speech
	// and not the moment the endpointer noticed.
	if got := endpointer.EndOffsetMS(); got != 3000 {
		t.Errorf("end offset = %dms, want 3000ms", got)
	}
	if obs.ElapsedMS != 3000+params.SilenceMS {
		t.Errorf("closed at %dms, want %dms", obs.ElapsedMS, 3000+params.SilenceMS)
	}
}

func TestEndpointerKeepsMidSentencePauseInOneUtterance(t *testing.T) {
	params := DefaultEndpointParams()
	endpointer := NewEndpointer(params)
	// A 500ms breath in the middle is shorter than SilenceMS, so it must not
	// split the utterance.
	obs := pushAll(endpointer, concat(
		noise(params, 50, quietRoom),
		noise(params, 60, speech),
		noise(params, 25, quietRoom),
		noise(params, 60, speech),
		noise(params, silenceFrames(params), quietRoom),
	))

	if !obs.Fired {
		t.Fatalf("endpointer did not close, phase %s", obs.Phase)
	}
	if obs.OnsetAtMS != 1000 {
		t.Errorf("onset = %dms, want the first utterance start at 1000ms", obs.OnsetAtMS)
	}
	if got := endpointer.EndOffsetMS(); got != 3900 {
		t.Errorf("end offset = %dms, want 3900ms (end of the second half)", got)
	}
}

func TestEndpointerDiscardsShortBurst(t *testing.T) {
	params := DefaultEndpointParams()
	endpointer := NewEndpointer(params)
	// A 100ms cough clears the onset bar but never reaches MinSpeechMS.
	obs := pushAll(endpointer, concat(
		noise(params, 50, quietRoom),
		noise(params, 5, speech),
		noise(params, 4*silenceFrames(params), quietRoom),
	))

	if obs.Fired {
		t.Fatalf("a cough closed an utterance: %s", obs.Reason)
	}
	if obs.Phase != Armed {
		t.Errorf("phase = %s, want armed after discarding the burst", obs.Phase)
	}
}

func TestEndpointerAdaptsToNoisyRoom(t *testing.T) {
	params := DefaultEndpointParams()
	endpointer := NewEndpointer(params)
	obs := pushAll(endpointer, concat(
		noise(params, 100, loudRoom),
		noise(params, 100, speech),
		noise(params, silenceFrames(params), loudRoom),
	))

	if !obs.Fired {
		t.Fatalf("endpointer did not close in a noisy room, phase %s", obs.Phase)
	}
	// The speech line has to have moved up with the room; a fixed -35 dB line
	// would sit below this floor and never see silence.
	if obs.ThresholdDB < -42 {
		t.Errorf("speech line = %.1f dB, want it lifted toward the -45 dB floor", obs.ThresholdDB)
	}
	if obs.SpeechMS != 2000 {
		t.Errorf("speech duration = %dms, want 2000ms", obs.SpeechMS)
	}
}

func TestEndpointerIgnoresSilenceOnly(t *testing.T) {
	params := DefaultEndpointParams()
	endpointer := NewEndpointer(params)
	obs := pushAll(endpointer, noise(params, 250, quietRoom))

	if obs.Fired {
		t.Fatalf("silence closed an utterance: %s", obs.Reason)
	}
	if obs.Phase != Armed {
		t.Errorf("phase = %s, want armed", obs.Phase)
	}
}

func TestEndpointerCapsUtteranceLength(t *testing.T) {
	params := DefaultEndpointParams()
	params.MaxUtteranceMS = 2000
	endpointer := NewEndpointer(params)
	obs := pushAll(endpointer, noise(params, 300, speech))

	if !obs.Fired {
		t.Fatalf("endpointer ignored the duration cap, phase %s", obs.Phase)
	}
	if obs.ElapsedMS != 2000 {
		t.Errorf("closed at %dms, want the 2000ms cap", obs.ElapsedMS)
	}
}

func TestEndpointParamsFillDefaults(t *testing.T) {
	params := EndpointParams{SilenceMS: 400}.withDefaults()
	if params.SilenceMS != 400 {
		t.Errorf("SilenceMS = %d, want the caller's 400", params.SilenceMS)
	}
	defaults := DefaultEndpointParams()
	if params.SampleRate != defaults.SampleRate || params.GateDB != defaults.GateDB {
		t.Errorf("unset fields = %+v, want the defaults filled in", params)
	}
}

package audio

import (
	"fmt"
	"math"
)

// Phase is where an Endpointer is inside one utterance.
type Phase int

const (
	// Armed means listening, with no confirmed speech yet.
	Armed Phase = iota
	// Speaking means an utterance is open.
	Speaking
	// Closed means the utterance ended; Observation.Reason says why.
	Closed
)

func (p Phase) String() string {
	switch p {
	case Speaking:
		return "speaking"
	case Closed:
		return "closed"
	default:
		return "armed"
	}
}

// EndpointParams tunes when an utterance starts and stops.
//
// The speech line is adaptive: it sits MarginDB above the room's learned noise
// floor, but never below GateDB. A fixed absolute threshold (what ffmpeg's
// silencedetect filter does) fails outright in a room whose noise floor is
// louder than the threshold, because no frame is ever quiet enough to count as
// silence and recording runs until the duration cap.
type EndpointParams struct {
	SampleRate int
	FrameMS    int

	// MarginDB is how far above the noise floor speech has to be.
	MarginDB float64
	// GateDB is the quietest a speech line may get, so faint fan and keyboard
	// noise in a very quiet room does not read as speech.
	GateDB float64

	// OnsetMS of speech-loud audio opens an utterance. Stops a door slam from
	// starting a recording.
	OnsetMS int
	// SilenceMS of quiet closes an utterance. This is the number that decides
	// whether auto-stop feels responsive or cuts people off mid-thought.
	SilenceMS int
	// MinSpeechMS must accumulate before silence can close an utterance. Stops
	// a cough from delivering a transcript.
	MinSpeechMS int
	// MaxUtteranceMS is a hard cap so a stuck detector cannot record forever.
	MaxUtteranceMS int
}

// DefaultEndpointParams are the values validated against synthetic speech,
// mid-sentence pauses, coughs, and noisy-room audio.
//
// SilenceMS is deliberately generous. A thinking pause and an end-of-sentence
// pause are indistinguishable by duration, so any threshold short enough to
// feel prompt also cuts people off mid-thought. Pressing the toggle ends an
// utterance instantly and is the real "I am done" signal; this is only the
// safety net for when you forget. Retune with `make proto-endpoint`.
func DefaultEndpointParams() EndpointParams {
	return EndpointParams{
		SampleRate:     16000,
		FrameMS:        20,
		MarginDB:       9,
		GateDB:         -55,
		OnsetMS:        120,
		SilenceMS:      2000,
		MinSpeechMS:    300,
		MaxUtteranceMS: 60000,
	}
}

func (p EndpointParams) withDefaults() EndpointParams {
	d := DefaultEndpointParams()
	if p.SampleRate <= 0 {
		p.SampleRate = d.SampleRate
	}
	if p.FrameMS <= 0 {
		p.FrameMS = d.FrameMS
	}
	if p.MarginDB == 0 {
		p.MarginDB = d.MarginDB
	}
	if p.GateDB == 0 {
		p.GateDB = d.GateDB
	}
	if p.OnsetMS <= 0 {
		p.OnsetMS = d.OnsetMS
	}
	if p.SilenceMS <= 0 {
		p.SilenceMS = d.SilenceMS
	}
	if p.MinSpeechMS < 0 {
		p.MinSpeechMS = d.MinSpeechMS
	}
	if p.MaxUtteranceMS <= 0 {
		p.MaxUtteranceMS = d.MaxUtteranceMS
	}
	return p
}

// FrameSamples is how many samples one frame holds.
func (p EndpointParams) FrameSamples() int {
	p = p.withDefaults()
	return p.SampleRate / 1000 * p.FrameMS
}

// Observation is the full endpointer state after one frame.
type Observation struct {
	Phase       Phase
	DB          float64
	FloorDB     float64
	ThresholdDB float64
	IsSpeech    bool

	OnsetAtMS  int
	SpeechMS   int
	TrailingMS int
	ElapsedMS  int

	// Fired is true on the frame where the utterance closed.
	Fired  bool
	Reason string
	// Rearmed is true on the frame where a burst too short to be speech was
	// discarded and the endpointer went back to listening.
	Rearmed bool
}

const (
	silenceDB      = -90.0
	floorFloorDB   = -75.0
	floorCeilingDB = -35.0
)

// Endpointer decides when an utterance has ended, from frames of mono PCM.
// It holds no I/O and no audio buffer: the caller keeps the samples.
type Endpointer struct {
	p EndpointParams

	phase     Phase
	floorDB   float64
	floorInit bool

	onsetRunMS int
	onsetAtMS  int
	speechMS   int
	trailingMS int
	elapsedMS  int
	reason     string
}

func NewEndpointer(p EndpointParams) *Endpointer {
	return &Endpointer{p: p.withDefaults(), floorDB: silenceDB}
}

func (e *Endpointer) Params() EndpointParams { return e.p }

// Rearm clears utterance state but keeps the learned noise floor, because the
// room did not change just because an utterance ended.
func (e *Endpointer) Rearm() {
	e.phase = Armed
	e.onsetRunMS = 0
	e.onsetAtMS = 0
	e.speechMS = 0
	e.trailingMS = 0
	e.elapsedMS = 0
	e.reason = ""
}

// EndOffsetMS is when speech actually stopped, measured from the arm point:
// the close time minus the silence waited through. Cutting audio here plus a
// short tail keeps whisper.cpp from hallucinating over a second of dead air.
func (e *Endpointer) EndOffsetMS() int { return e.elapsedMS - e.trailingMS }

// Push feeds one frame of mono PCM and reports the resulting state.
func (e *Endpointer) Push(samples []int16) Observation {
	db := frameDB(samples)
	e.elapsedMS += e.p.FrameMS

	threshold := e.threshold()
	isSpeech := db > threshold
	e.updateFloor(db, isSpeech)

	obs := Observation{
		DB:          db,
		FloorDB:     e.floorDB,
		ThresholdDB: threshold,
		IsSpeech:    isSpeech,
	}

	switch e.phase {
	case Armed:
		if isSpeech {
			e.onsetRunMS += e.p.FrameMS
			if e.onsetRunMS >= e.p.OnsetMS {
				e.phase = Speaking
				e.onsetAtMS = e.elapsedMS - e.onsetRunMS
				e.speechMS = e.onsetRunMS
				e.trailingMS = 0
			}
		} else {
			e.onsetRunMS = 0
		}
	case Speaking:
		if isSpeech {
			e.speechMS += e.p.FrameMS
			e.trailingMS = 0
		} else {
			e.trailingMS += e.p.FrameMS
			switch {
			case e.trailingMS >= e.p.SilenceMS && e.speechMS >= e.p.MinSpeechMS:
				e.close(fmt.Sprintf("%dms of silence", e.trailingMS))
			case e.trailingMS >= 3*e.p.SilenceMS:
				// Loud enough to look like onset, too short to be speech.
				// Treat it as noise and keep listening.
				e.Rearm()
				obs.Rearmed = true
			}
		}
		if e.phase == Speaking && e.elapsedMS >= e.p.MaxUtteranceMS {
			e.close("reached the maximum utterance length")
		}
	}

	obs.Phase = e.phase
	obs.OnsetAtMS = e.onsetAtMS
	obs.SpeechMS = e.speechMS
	obs.TrailingMS = e.trailingMS
	obs.ElapsedMS = e.elapsedMS
	obs.Fired = e.phase == Closed
	obs.Reason = e.reason
	return obs
}

func (e *Endpointer) close(reason string) {
	e.phase = Closed
	e.reason = reason
}

func (e *Endpointer) threshold() float64 {
	return math.Max(e.floorDB+e.p.MarginDB, e.p.GateDB)
}

// updateFloor tracks the noise floor down quickly and up slowly. Rooms get
// louder gradually, but the quietest recent frame is the best evidence of what
// silence sounds like here.
func (e *Endpointer) updateFloor(db float64, isSpeech bool) {
	switch {
	case !e.floorInit:
		e.floorDB = db
		e.floorInit = true
	case db < e.floorDB:
		e.floorDB += (db - e.floorDB) * 0.35
	case !isSpeech:
		e.floorDB += (db - e.floorDB) * 0.02
	}
	// Bound the estimate at both ends. Below floorFloorDB is digital silence,
	// and above floorCeilingDB the "floor" is almost certainly speech that
	// started on the first frame — without the ceiling that speech sets the
	// line above itself and the whole first utterance is missed.
	e.floorDB = math.Min(math.Max(e.floorDB, floorFloorDB), floorCeilingDB)
}

func frameDB(samples []int16) float64 {
	if len(samples) == 0 {
		return silenceDB
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(len(samples)))
	if rms < 1 {
		return silenceDB
	}
	return 20 * math.Log10(rms/32768)
}

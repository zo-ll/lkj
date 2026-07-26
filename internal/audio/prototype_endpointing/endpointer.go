// PROTOTYPE — throwaway. See README.md in this directory.
//
// This file is the part worth keeping: a pure endpointing state machine with no
// I/O, no terminal code, and no dependency on the rest of lkj. If the tuning
// validates, change the package clause to `audio` and drop it into internal/audio.
package main

import (
	"fmt"
	"math"
)

// Strategy selects how the speech/silence line is chosen.
type Strategy int

const (
	// Adaptive tracks the room's noise floor and puts the speech line a fixed
	// margin above it.
	Adaptive Strategy = iota
	// Fixed uses one absolute dBFS line for every room. These are the same
	// semantics as ffmpeg's silencedetect filter.
	Fixed
)

func (s Strategy) String() string {
	if s == Fixed {
		return "fixed"
	}
	return "adaptive"
}

// Phase is where the endpointer is in one utterance.
type Phase int

const (
	// Armed means listening, no confirmed speech yet.
	Armed Phase = iota
	// Speaking means onset was confirmed and the utterance is open.
	Speaking
	// Closed means this utterance is over; Reason says why.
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

type Params struct {
	SampleRate int
	FrameMS    int

	Strategy Strategy

	// Fixed strategy: absolute speech line.
	ThresholdDB float64

	// Adaptive strategy: speech line is noise floor + MarginDB, but never
	// below GateDB. The gate stops a very quiet room from making faint
	// keyboard and fan noise look like speech.
	MarginDB float64
	GateDB   float64

	// OnsetMS of speech-loud frames confirms an utterance started.
	OnsetMS int
	// HangoverMS of silence after confirmed speech ends the utterance. This is
	// the single number that decides whether auto-paste feels snappy or cuts
	// people off mid-thought.
	HangoverMS int
	// MinSpeechMS of speech is required before hangover can close an
	// utterance. Guards against a cough or a chair creak paste-triggering.
	MinSpeechMS int
	// MaxUtteranceMS is a hard cap so a stuck detector cannot record forever.
	MaxUtteranceMS int
	// NoSpeechTimeoutMS closes an armed-but-silent session.
	NoSpeechTimeoutMS int
}

func DefaultParams() Params {
	return Params{
		SampleRate:        16000,
		FrameMS:           20,
		Strategy:          Adaptive,
		ThresholdDB:       -35,
		MarginDB:          9,
		GateDB:            -55,
		OnsetMS:           120,
		HangoverMS:        2000,
		MinSpeechMS:       300,
		MaxUtteranceMS:    60000,
		NoSpeechTimeoutMS: 0, // 0 disables; the prototype listens forever
	}
}

// Observation is the full state after one frame, so a caller can render it
// without reaching into the endpointer.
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

	// Fired is true on the one frame where the utterance closes.
	Fired  bool
	Reason string
	// Rearmed is true on the frame where a too-short noise burst was
	// discarded and the endpointer went back to listening.
	Rearmed bool
}

const silenceDB = -90.0

type Endpointer struct {
	p Params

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

func New(p Params) *Endpointer {
	return &Endpointer{p: p, floorDB: silenceDB}
}

func (e *Endpointer) Params() Params { return e.p }

// SetParams retunes a live endpointer. The learned noise floor survives, since
// the room did not change just because a knob moved.
func (e *Endpointer) SetParams(p Params) { e.p = p }

// Rearm resets utterance state and keeps the learned noise floor.
func (e *Endpointer) Rearm() {
	e.phase = Armed
	e.onsetRunMS = 0
	e.onsetAtMS = 0
	e.speechMS = 0
	e.trailingMS = 0
	e.elapsedMS = 0
	e.reason = ""
}

// EndOffsetMS is where the speech actually stopped, measured from the arm
// point: the close time minus the silence we waited through. Cutting the WAV
// here plus a short tail keeps whisper from chewing on a second of room noise.
func (e *Endpointer) EndOffsetMS() int { return e.elapsedMS - e.trailingMS }

// Push feeds one frame of mono PCM and returns the resulting state.
func (e *Endpointer) Push(samples []int16) Observation {
	db := frameDB(samples)
	e.elapsedMS += e.p.FrameMS

	threshold := e.threshold()
	isSpeech := db > threshold
	e.updateFloor(db, isSpeech)

	obs := Observation{
		Phase:       e.phase,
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
		if e.p.NoSpeechTimeoutMS > 0 && e.elapsedMS >= e.p.NoSpeechTimeoutMS {
			e.close("no speech before timeout")
		}
	case Speaking:
		if isSpeech {
			e.speechMS += e.p.FrameMS
			e.trailingMS = 0
		} else {
			e.trailingMS += e.p.FrameMS
			switch {
			case e.trailingMS >= e.p.HangoverMS && e.speechMS >= e.p.MinSpeechMS:
				e.close(fmt.Sprintf("%dms silence", e.trailingMS))
			case e.trailingMS >= 3*e.p.HangoverMS:
				// Loud enough to look like onset, too short to be speech.
				// Treat it as noise and keep listening.
				e.Rearm()
				obs.Rearmed = true
			}
		}
		if e.phase == Speaking && e.elapsedMS >= e.p.MaxUtteranceMS {
			e.close("hit max duration")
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
	if e.p.Strategy == Fixed {
		return e.p.ThresholdDB
	}
	return math.Max(e.floorDB+e.p.MarginDB, e.p.GateDB)
}

// updateFloor tracks the noise floor down quickly and up slowly. Rooms get
// noisier gradually (a fan spinning up) but the quietest recent frame is the
// best evidence of what silence sounds like here.
func (e *Endpointer) updateFloor(db float64, isSpeech bool) {
	if !e.floorInit {
		e.floorDB = db
		e.floorInit = true
		return
	}
	switch {
	case db < e.floorDB:
		e.floorDB += (db - e.floorDB) * 0.35
	case !isSpeech:
		e.floorDB += (db - e.floorDB) * 0.02
	}
	if e.floorDB < -75 {
		e.floorDB = -75
	}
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

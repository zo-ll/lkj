package audio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

// SileroVAD classifies speech with whisper.cpp's bundled Silero model.
//
// Frame energy only distinguishes loud from quiet, which fails on a microphone
// whose noise floor reaches speech level: on the internal laptop mic this was
// written against, a quarter of silent frames read as speech at any usable
// threshold, so an utterance never closed. Silero decides whether audio is
// speech, not whether it is loud.
//
// The detector shells out to whisper.cpp's speech-segments example. That costs
// a process per call, but the model is small: about 12ms for a 3 second window
// and 25ms for 11 seconds, so polling a few times a second is affordable.
type SileroVAD struct {
	Bin       string
	ModelPath string
	// Threshold is Silero's speech probability cut-off. Zero uses the model
	// default.
	Threshold float64
	Threads   int
}

// speechSegment is a stretch of speech, in milliseconds from the start of the
// audio it was detected in.
type speechSegment struct {
	startMS int
	endMS   int
}

func (v SileroVAD) Validate() error {
	if v.Bin == "" {
		return errors.New("vad binary path is empty")
	}
	if _, err := exec.LookPath(v.Bin); err != nil {
		if _, statErr := os.Stat(v.Bin); statErr != nil {
			return fmt.Errorf("vad binary %q: %w", v.Bin, err)
		}
	}
	if v.ModelPath == "" {
		return errors.New("vad model path is empty")
	}
	if _, err := os.Stat(v.ModelPath); err != nil {
		return fmt.Errorf("vad model: %w", err)
	}
	return nil
}

// Segments reports the speech found in mono PCM.
func (v SileroVAD) Segments(ctx context.Context, samples []int16, sampleRate int) ([]speechSegment, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	path, err := writeWAV(samples, sampleRate)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)

	args := []string{"-f", path, "-vm", v.ModelPath, "-np"}
	if v.Threshold > 0 {
		args = append(args, "-vt", strconv.FormatFloat(v.Threshold, 'f', 2, 64))
	}
	if v.Threads > 0 {
		args = append(args, "-t", strconv.Itoa(v.Threads))
	}
	cmd := exec.CommandContext(ctx, v.Bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("detect speech with %s: %w: %s", v.Bin, err, stderr.String())
	}
	return parseSpeechSegments(stdout.String()), nil
}

// whisper.cpp prints segment bounds in centiseconds.
var vadSegmentLine = regexp.MustCompile(`start\s*=\s*([0-9.]+),\s*end\s*=\s*([0-9.]+)`)

func parseSpeechSegments(output string) []speechSegment {
	matches := vadSegmentLine.FindAllStringSubmatch(output, -1)
	segments := make([]speechSegment, 0, len(matches))
	for _, match := range matches {
		start, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			continue
		}
		end, err := strconv.ParseFloat(match[2], 64)
		if err != nil {
			continue
		}
		segments = append(segments, speechSegment{startMS: int(start * 10), endMS: int(end * 10)})
	}
	return segments
}

// vadDecision is the endpointing verdict for one buffer of audio.
type vadDecision struct {
	// Speaking is true once any speech has been found.
	Speaking bool
	// OnsetMS and LastSpeechEndMS bound the speech, measured from the start of
	// the buffer that was analysed.
	OnsetMS         int
	LastSpeechEndMS int
	SpeechMS        int
	TrailingMS      int

	Done   bool
	Reason string
}

// decideFromSegments endpoints an utterance from Silero's segments. It keeps
// the same guarantees as the energy path: a pause shorter than SilenceMS does
// not split an utterance, an utterance too short to be speech never closes
// one, and a hard cap stops runaway recording.
func decideFromSegments(segments []speechSegment, bufferMS int, p EndpointParams) vadDecision {
	p = p.withDefaults()
	decision := vadDecision{}

	var speech int
	for _, segment := range segments {
		speech += segment.endMS - segment.startMS
	}
	decision.SpeechMS = speech

	if len(segments) == 0 {
		if bufferMS >= p.MaxUtteranceMS {
			decision.Done = true
			decision.Reason = "reached the maximum utterance length"
		}
		return decision
	}

	decision.Speaking = true
	decision.OnsetMS = segments[0].startMS
	decision.LastSpeechEndMS = segments[len(segments)-1].endMS
	decision.TrailingMS = bufferMS - decision.LastSpeechEndMS
	if decision.TrailingMS < 0 {
		decision.TrailingMS = 0
	}

	switch {
	case decision.TrailingMS >= p.SilenceMS && decision.SpeechMS >= p.MinSpeechMS:
		decision.Done = true
		decision.Reason = fmt.Sprintf("%dms of silence", decision.TrailingMS)
	case bufferMS >= p.MaxUtteranceMS:
		decision.Done = true
		decision.Reason = "reached the maximum utterance length"
	}
	return decision
}

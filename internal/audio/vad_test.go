package audio

import "testing"

func TestParseSpeechSegmentsConvertsCentiseconds(t *testing.T) {
	// whisper.cpp reports bounds in centiseconds; this is real output for an
	// 11 second file, so the last segment must land at 10.59s.
	output := `
Detected 2 speech segments:
Speech segment 0: start = 29.00, end = 221.00
Speech segment 1: start = 816.00, end = 1059.00
`
	segments := parseSpeechSegments(output)
	if len(segments) != 2 {
		t.Fatalf("parsed %d segments, want 2", len(segments))
	}
	if segments[0] != (speechSegment{startMS: 290, endMS: 2210}) {
		t.Errorf("first segment = %+v, want 290ms-2210ms", segments[0])
	}
	if segments[1] != (speechSegment{startMS: 8160, endMS: 10590}) {
		t.Errorf("last segment = %+v, want 8160ms-10590ms", segments[1])
	}
}

func TestParseSpeechSegmentsHandlesNoSpeech(t *testing.T) {
	if segments := parseSpeechSegments("Detected 0 speech segments:\n"); len(segments) != 0 {
		t.Fatalf("parsed %d segments from silence, want 0", len(segments))
	}
}

func TestDecideFromSegmentsClosesAfterSilence(t *testing.T) {
	params := DefaultEndpointParams()
	segments := []speechSegment{{startMS: 500, endMS: 3000}}
	decision := decideFromSegments(segments, 3000+params.SilenceMS, params)

	if !decision.Done {
		t.Fatalf("decision did not close: %+v", decision)
	}
	if decision.OnsetMS != 500 || decision.LastSpeechEndMS != 3000 {
		t.Errorf("bounds = %d-%d, want 500-3000", decision.OnsetMS, decision.LastSpeechEndMS)
	}
	if decision.TrailingMS != params.SilenceMS {
		t.Errorf("trailing = %dms, want %dms", decision.TrailingMS, params.SilenceMS)
	}
}

func TestDecideFromSegmentsWaitsWhileSilenceIsShort(t *testing.T) {
	params := DefaultEndpointParams()
	segments := []speechSegment{{startMS: 500, endMS: 3000}}
	decision := decideFromSegments(segments, 3000+params.SilenceMS-100, params)

	if decision.Done {
		t.Fatalf("closed %dms early: %+v", 100, decision)
	}
	if !decision.Speaking {
		t.Error("speech was found, so the utterance is open")
	}
}

func TestDecideFromSegmentsKeepsMidSentencePauseTogether(t *testing.T) {
	params := DefaultEndpointParams()
	// A gap between segments is a pause inside one utterance; only silence
	// after the *last* segment can end it.
	segments := []speechSegment{
		{startMS: 500, endMS: 2000},
		{startMS: 2000 + params.SilenceMS + 500, endMS: 6000},
	}
	decision := decideFromSegments(segments, 6000+100, params)

	if decision.Done {
		t.Fatalf("a mid-utterance pause closed the utterance: %+v", decision)
	}
	if decision.OnsetMS != 500 {
		t.Errorf("onset = %dms, want the first segment at 500ms", decision.OnsetMS)
	}
	if decision.LastSpeechEndMS != 6000 {
		t.Errorf("end = %dms, want the last segment at 6000ms", decision.LastSpeechEndMS)
	}
}

func TestDecideFromSegmentsIgnoresTooShortSpeech(t *testing.T) {
	params := DefaultEndpointParams()
	// A cough: real speech to Silero, but shorter than MinSpeechMS.
	segments := []speechSegment{{startMS: 100, endMS: 100 + params.MinSpeechMS - 50}}
	decision := decideFromSegments(segments, 100+params.MinSpeechMS+params.SilenceMS*2, params)

	if decision.Done {
		t.Fatalf("a burst shorter than MinSpeechMS closed an utterance: %+v", decision)
	}
}

func TestDecideFromSegmentsIgnoresSilenceOnly(t *testing.T) {
	params := DefaultEndpointParams()
	decision := decideFromSegments(nil, 30000, params)

	if decision.Done || decision.Speaking {
		t.Fatalf("silence opened or closed an utterance: %+v", decision)
	}
}

func TestDecideFromSegmentsCapsRunawayRecording(t *testing.T) {
	params := DefaultEndpointParams()
	params.MaxUtteranceMS = 5000
	// Still talking, but the cap has to win so recording cannot run forever.
	decision := decideFromSegments([]speechSegment{{startMS: 0, endMS: 5000}}, 5000, params)

	if !decision.Done {
		t.Fatalf("the duration cap did not close the utterance: %+v", decision)
	}
	if decision.Reason == "" {
		t.Error("a closed utterance should say why")
	}
}

func TestDecideFromSegmentsCapsEvenWithoutSpeech(t *testing.T) {
	params := DefaultEndpointParams()
	params.MaxUtteranceMS = 5000
	decision := decideFromSegments(nil, 5000, params)

	if !decision.Done {
		t.Fatalf("silence ran past the cap without closing: %+v", decision)
	}
}

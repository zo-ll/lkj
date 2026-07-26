package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type Config struct {
	STTBackend   string `json:"stt_backend"`
	WhisperBin   string `json:"whisper_bin"`
	ModelPath    string `json:"model_path"`
	Language     string `json:"language"`
	Threads      int    `json:"threads"`
	RecordDevice string `json:"record_device"`
	Output       string `json:"output"`
	HTTPURL      string `json:"http_url"`
	FilePath     string `json:"file_path"`

	// AutoStop ends an utterance when the speaker stops, instead of waiting
	// for a second toggle.
	AutoStop bool `json:"auto_stop"`
	// AutoStopSilenceMS is the pause that counts as "done talking". Raise it
	// if lkj cuts you off mid-thought; lower it for a snappier paste.
	AutoStopSilenceMS int `json:"auto_stop_silence_ms"`
	// AutoStopMarginDB is how far above the room's noise floor speech has to
	// be, and AutoStopGateDB is the quietest that line may get. Zero means the
	// built-in default.
	AutoStopMarginDB float64 `json:"auto_stop_margin_db"`
	AutoStopGateDB   float64 `json:"auto_stop_gate_db"`
	// AutoStopMaxSeconds caps a single utterance.
	AutoStopMaxSeconds int `json:"auto_stop_max_seconds"`

	// HTTPHeaders are sent with every HTTP sink request, so credentials do not
	// have to be embedded in http_url.
	HTTPHeaders map[string]string `json:"http_headers"`
	// HTTPAllowInsecure permits plaintext http to a non-loopback host, which
	// sends transcripts across the network unencrypted.
	HTTPAllowInsecure bool `json:"http_allow_insecure"`

	// LogTranscripts writes the text of every utterance into the daemon log,
	// which has no expiry. Off by default so dictated passwords and private
	// messages are not recorded permanently; useful when debugging.
	LogTranscripts bool `json:"log_transcripts"`

	// VADModelPath enables Silero speech detection instead of frame energy.
	// Energy cannot endpoint on a microphone whose noise floor reaches speech
	// level; Silero decides whether audio is speech rather than whether it is
	// loud. Empty falls back to energy.
	VADModelPath string `json:"vad_model_path"`
	// VADBin is whisper.cpp's speech-segments helper.
	VADBin string `json:"vad_bin"`
	// VADThreshold is Silero's speech probability cut-off; zero uses the
	// model default.
	VADThreshold float64 `json:"vad_threshold"`

	// PasteMethod is how the paste sink inserts text: "type" sends one
	// synthetic keystroke per character, "clipboard" copies the transcript and
	// sends PasteChord. Typing is universal but arrives as a fast burst that
	// some terminal applications drop; the clipboard route is one keystroke
	// regardless of length.
	PasteMethod string `json:"paste_method"`
	// PasteChord is the shortcut that pastes in the target application.
	// Terminals normally use ctrl+shift+v, most other apps ctrl+v.
	PasteChord string `json:"paste_chord"`
	// PasteDelayMS paces typed keystrokes. Zero is fastest; raise it if an
	// application loses characters.
	PasteDelayMS int `json:"paste_delay_ms"`
}

func Default() Config {
	return Config{
		STTBackend:         "whispercpp",
		WhisperBin:         "whisper-cli",
		Output:             "stdout",
		AutoStop:           true,
		AutoStopSilenceMS:  2000,
		AutoStopMarginDB:   9,
		AutoStopGateDB:     -55,
		AutoStopMaxSeconds: 60,
		PasteMethod:        "type",
		PasteChord:         "ctrl+shift+v",
	}
}

func DefaultPath() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "lkj", "config.json")
	}
	return filepath.Join(".", "config.json")
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		path = DefaultPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Save writes the config privately and atomically. It can hold credentials:
// http_url commonly carries a token, so it is not world-readable, and a
// half-written file must never replace a good one.
func Save(path string, cfg Config) error {
	if path == "" {
		path = DefaultPath()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	temp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	// A config written before this change may still be world-readable.
	return os.Chmod(path, 0o600)
}

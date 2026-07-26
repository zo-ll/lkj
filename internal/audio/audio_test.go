package audio

import (
	"reflect"
	"testing"
)

func TestRecorderForToolFFmpegLinux(t *testing.T) {
	rec, err := recorderForTool("linux", "ffmpeg", "/tmp/in.wav", 2.5, "")
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "ffmpeg", Args: []string{"-hide_banner", "-loglevel", "error", "-y", "-f", "pulse", "-i", "default", "-t", "2.5", "-ar", "16000", "-ac", "1", "/tmp/in.wav"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("recorder command = %#v, want %#v", rec, want)
	}
}

func TestRecorderForToolFFmpegLinuxWithDevice(t *testing.T) {
	rec, err := recorderForTool("linux", "ffmpeg", "/tmp/in.wav", 2.5, "alsa_input.usb-mic")
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "ffmpeg", Args: []string{"-hide_banner", "-loglevel", "error", "-y", "-f", "pulse", "-i", "alsa_input.usb-mic", "-t", "2.5", "-ar", "16000", "-ac", "1", "/tmp/in.wav"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("recorder command = %#v, want %#v", rec, want)
	}
}

func TestRecorderForToolARecordLinuxWithDevice(t *testing.T) {
	rec, err := recorderForTool("linux", "arecord", "/tmp/in.wav", 1.2, "hw:1,0")
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "arecord", Args: []string{"-q", "-d", "2", "-f", "S16_LE", "-r", "16000", "-c", "1", "-D", "hw:1,0", "/tmp/in.wav"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("recorder command = %#v, want %#v", rec, want)
	}
}

func TestRecorderForToolFFmpegWindows(t *testing.T) {
	rec, err := recorderForTool("windows", "ffmpeg", `C:\Temp\in.wav`, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "ffmpeg", Args: []string{"-hide_banner", "-loglevel", "error", "-y", "-f", "dshow", "-i", "audio=default", "-t", "2", "-ar", "16000", "-ac", "1", `C:\Temp\in.wav`}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("recorder command = %#v, want %#v", rec, want)
	}
}

func TestFindRecorderPrefersFFmpegOnLinux(t *testing.T) {
	rec, err := findRecorder("linux", "/tmp/in.wav", 1, "", func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "/usr/bin/ffmpeg" {
		t.Fatalf("recorder = %q, want /usr/bin/ffmpeg", rec.Name)
	}
}

func TestRecorderForToolRecRejectsDevice(t *testing.T) {
	_, err := recorderForTool("linux", "rec", "/tmp/in.wav", 1, "mic")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestRecorderForToolFFmpegWithoutDuration(t *testing.T) {
	rec, err := recorderForTool("linux", "ffmpeg", "/tmp/in.wav", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "ffmpeg", Args: []string{"-hide_banner", "-loglevel", "error", "-y", "-f", "pulse", "-i", "default", "-ar", "16000", "-ac", "1", "/tmp/in.wav"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("recorder command = %#v, want %#v", rec, want)
	}
}

func TestRawRecorderForToolFFmpegLinux(t *testing.T) {
	rec, err := rawRecorderForTool("linux", "ffmpeg", "alsa_input.usb-mic", 16000)
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "ffmpeg", Args: []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", "pulse", "-i", "alsa_input.usb-mic", "-ar", "16000", "-ac", "1", "-f", "s16le", "-"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("raw recorder command = %#v, want %#v", rec, want)
	}
}

func TestRawRecorderForToolARecordLinux(t *testing.T) {
	rec, err := rawRecorderForTool("linux", "arecord", "hw:1,0", 16000)
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "arecord", Args: []string{"-q", "-t", "raw", "-f", "S16_LE", "-r", "16000", "-c", "1", "-D", "hw:1,0"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("raw recorder command = %#v, want %#v", rec, want)
	}
}

func TestRawRecorderForToolRecStreamsToStdout(t *testing.T) {
	rec, err := rawRecorderForTool("linux", "rec", "", 16000)
	if err != nil {
		t.Fatal(err)
	}
	want := recorderCommand{Name: "rec", Args: []string{"-q", "-r", "16000", "-c", "1", "-b", "16", "-e", "signed-integer", "-t", "raw", "-"}}
	if !reflect.DeepEqual(rec, want) {
		t.Fatalf("raw recorder command = %#v, want %#v", rec, want)
	}
}

func TestFindRawRecorderPrefersFFmpegOnLinux(t *testing.T) {
	rec, err := findRawRecorder("linux", "", 16000, func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "/usr/bin/ffmpeg" {
		t.Fatalf("raw recorder = %q, want /usr/bin/ffmpeg", rec.Name)
	}
}

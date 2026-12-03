package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// splitAnnexB quebra um H264 Annex B em unidades de acesso (um quadro cada,
// com SPS/PPS grudados no quadro seguinte).
func splitAnnexB(b []byte) [][]byte {
	var starts []int
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			s := i
			if i > 0 && b[i-1] == 0 {
				s = i - 1
			}
			starts = append(starts, s)
			i += 2
		}
	}
	var aus [][]byte
	cur := -1
	for k, s := range starts {
		end := len(b)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		hdr := s + 3
		if b[s+2] == 0 {
			hdr = s + 4
		}
		t := b[hdr] & 0x1f
		if cur < 0 {
			cur = s
		}
		if t == 1 || t == 5 {
			aus = append(aus, b[cur:end])
			cur = -1
		}
	}
	return aus
}

func TestRecorderVideoMP4(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("sem ffmpeg")
	}
	dir := t.TempDir()
	t.Setenv("WACALLS_RECORDING_DIR", dir)
	src := filepath.Join(dir, "src.h264")
	gen := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=160x120:rate=15:duration=4",
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-profile:v", "baseline", "-g", "15", "-bf", "0", "-f", "h264", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg sem libx264? %v %s", err, out)
	}
	raw, _ := os.ReadFile(src)
	aus := splitAnnexB(raw)
	if len(aus) < 50 {
		t.Fatalf("poucos quadros: %d", len(aus))
	}
	r := newCallRecorder("vidtest", slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now())
	r.enableVideo()
	// 4,5 s de áudio (20 ms por quadro) e o vídeo começando em 0,5 s
	for i := 0; i < 225; i++ {
		r.pushAudio(sidePeer, time.Duration(i+1)*20*time.Millisecond, make([]float32, 320))
		time.Sleep(200 * time.Microsecond)
	}
	for i, au := range aus {
		r.pushVideo(500*time.Millisecond+time.Duration(i)*time.Second/15, au)
		time.Sleep(200 * time.Microsecond)
	}
	path, secs, ok := r.finish()
	if !ok || path == "" || secs < 3 {
		t.Fatalf("mp3: ok=%v secs=%d", ok, secs)
	}
	if r.finishedMP4 == "" || r.finishedMP4N == 0 {
		t.Fatal("mp4 não gerado")
	}
	if _, err := os.Stat(filepath.Join(dir, "vidtest.video.h264")); !os.IsNotExist(err) {
		t.Fatal("h264 temporário não foi apagado")
	}
	probe := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_type,codec_name,width,height", "-of", "csv=p=0", r.finishedMP4)
	var out bytes.Buffer
	probe.Stdout = &out
	if err := probe.Run(); err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "h264,video,160,120") && !strings.Contains(got, "h264,160,120,video") {
		t.Fatalf("stream de vídeo inesperado: %q", got)
	}
	if !strings.Contains(got, "aac") {
		t.Fatalf("sem áudio aac: %q", got)
	}
}

func TestH264HasIDR(t *testing.T) {
	if !h264HasIDR([]byte{0, 0, 0, 1, 0x67, 1, 2}) || !h264HasIDR([]byte{0, 0, 1, 0x65, 9}) {
		t.Fatal("SPS/IDR não detectado")
	}
	if h264HasIDR([]byte{0, 0, 0, 1, 0x41, 1}) {
		t.Fatal("P-frame não é chave")
	}
}

// Sem record_video não cria arquivo de vídeo nem MP4.
func TestRecorderNoVideoByDefault(t *testing.T) {
	r := newCallRecorder("x", slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now())
	r.writePeerVideo([]byte{0, 0, 1, 0x65})
	if r.video || r.vidCh != nil {
		t.Fatal("vídeo ligado sem enableVideo")
	}
	var nilRec *callRecorder
	nilRec.writePeerVideo([]byte{1}) // ac.recorder nil (gravação desligada)
}

func TestRecordVideoFor(t *testing.T) {
	for _, c := range []struct {
		env         string
		wants, want bool
	}{
		{"", true, true}, {"", false, false},
		{"off", true, false}, {"on", false, true}, {"allow", true, true}, {"OFF", true, false},
	} {
		t.Setenv("WACALLS_RECORDING_VIDEO", c.env)
		if got := recordVideoFor(c.wants); got != c.want {
			t.Fatalf("env=%q conta=%v: got %v want %v", c.env, c.wants, got, c.want)
		}
	}
}

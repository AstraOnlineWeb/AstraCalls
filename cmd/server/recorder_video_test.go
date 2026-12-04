package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// genAUs gera um H264 Annex B de teste (160x120, 15 fps) e devolve os quadros.
func genAUs(t *testing.T, dir, name string, secs int) [][]byte {
	t.Helper()
	src := filepath.Join(dir, name+".h264")
	gen := exec.Command("ffmpeg", "-y", "-f", "lavfi", "-i", "testsrc=size=160x120:rate=15:duration="+strconv.Itoa(secs),
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-profile:v", "baseline", "-g", "15", "-bf", "0", "-f", "h264", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg sem libx264? %v %s", err, out)
	}
	raw, _ := os.ReadFile(src)
	aus := splitAnnexB(raw)
	if len(aus) < 30 {
		t.Fatalf("poucos quadros: %d", len(aus))
	}
	return aus
}

func probeStreams(t *testing.T, path string) string {
	t.Helper()
	probe := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0", path)
	var out bytes.Buffer
	probe.Stdout = &out
	if err := probe.Run(); err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	return out.String()
}

// runRecorder simula 4,5 s de ligação com vídeo do contato (e do atendente).
func runRecorder(t *testing.T, format string, withAgent bool) *callRecorder {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("sem ffmpeg")
	}
	dir := t.TempDir()
	t.Setenv("WACALLS_RECORDING_DIR", dir)
	contact := genAUs(t, dir, "src-contact", 4)
	var agent [][]byte
	if withAgent {
		agent = genAUs(t, dir, "src-agent", 4)
	}
	r := newCallRecorder("vidtest", slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now())
	r.enableVideo(format)
	for i := 0; i < 225; i++ {
		r.pushAudio(sidePeer, time.Duration(i+1)*20*time.Millisecond, make([]float32, 320))
		time.Sleep(200 * time.Microsecond)
	}
	for i := range contact {
		at := 500*time.Millisecond + time.Duration(i)*time.Second/15
		r.pushVideo(sidePeer, at, contact[i])
		if i < len(agent) {
			r.pushVideo(sideBrowser, at, agent[i])
		}
		time.Sleep(200 * time.Microsecond)
	}
	if _, secs, ok := r.finish(); !ok || secs < 3 {
		t.Fatalf("mp3: ok=%v secs=%d", ok, secs)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "vidtest.") && strings.HasSuffix(e.Name(), ".h264") {
			t.Fatalf("h264 temporário não foi apagado: %s", e.Name())
		}
	}
	return r
}

func TestRecorderVideoContact(t *testing.T) {
	r := runRecorder(t, "", true) // padrão = contact; vídeo do atendente ignorado
	if len(r.videos) != 1 || r.videos[0].Kind != "contact" {
		t.Fatalf("videos=%+v", r.videos)
	}
	if got := probeStreams(t, r.videos[0].Path); !strings.Contains(got, "h264,160,120") || !strings.Contains(got, "aac") {
		t.Fatalf("streams: %q", got)
	}
}

func TestRecorderVideoSeparate(t *testing.T) {
	r := runRecorder(t, "separate", true)
	if len(r.videos) != 2 {
		t.Fatalf("quer 2 MP4, veio %+v", r.videos)
	}
	kinds := r.videos[0].Kind + "," + r.videos[1].Kind
	if !strings.Contains(kinds, "contact") || !strings.Contains(kinds, "agent") {
		t.Fatalf("kinds=%s", kinds)
	}
}

func TestRecorderVideoSideBySide(t *testing.T) {
	r := runRecorder(t, "side_by_side", true)
	if len(r.videos) != 1 || r.videos[0].Kind != "side_by_side" {
		t.Fatalf("videos=%+v", r.videos)
	}
	// 160x120 → 320x240 cada, lado a lado = 640x240
	if got := probeStreams(t, r.videos[0].Path); !strings.Contains(got, "h264,640,240") {
		t.Fatalf("streams: %q", got)
	}
}

// Lado a lado sem vídeo do atendente (câmera desligada) cai no do contato.
func TestRecorderVideoSideBySideFallback(t *testing.T) {
	r := runRecorder(t, "side_by_side", false)
	if len(r.videos) != 1 || r.videos[0].Kind != "contact" {
		t.Fatalf("videos=%+v", r.videos)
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
	r.writeAgentVideo([]byte{0, 0, 1, 0x65})
	if r.video || r.vids[0] != nil || r.vids[1] != nil {
		t.Fatal("vídeo ligado sem enableVideo")
	}
	var nilRec *callRecorder
	nilRec.writePeerVideo([]byte{1}) // ac.recorder nil (gravação desligada)
	nilRec.writeAgentVideo([]byte{1})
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

func TestNormalizeRecVideoFormat(t *testing.T) {
	for in, want := range map[string]string{"": "contact", "x": "contact", "separate": "separate", "B": "separate", "side_by_side": "side_by_side", "c": "side_by_side"} {
		if got := normalizeRecVideoFormat(in); got != want {
			t.Fatalf("%q → %q, quer %q", in, got, want)
		}
	}
}

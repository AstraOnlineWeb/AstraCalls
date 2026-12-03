package main

// Motor de gravação de chamada — baseado na contribuição de @Mercantes
// (PR #12, feat/call-recording-webhook). Captura o PCM dos dois lados
// (peer/WhatsApp e navegador), mixa numa trilha mono alinhada no tempo e, ao
// fim da chamada, encoda um MP3. Aqui a gravação é opt-in POR SESSÃO (ver
// Session.recording) e a entrega é via Chatwoot (nota privada) + webhook.

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	recSampleRate = 16000
	// Teto de segurança: 60 min de áudio (16k * 60 * 60 floats ≈ 230 MB). Acima
	// disso paramos de acumular para não estourar memória numa chamada presa.
	recMaxSamples = recSampleRate * 60 * 60
	// Canal de captura: ~5 s de frames de 20 ms por lado. Em sobrecarga a escrita
	// no hot path de mídia descarta o frame em vez de bloquear a ligação ao vivo.
	recChanCap = 512
	// Chamadas muito curtas não têm conteúdo útil — não geram arquivo.
	recMinSeconds = 3
	// Limiar de ressincronização do posicionamento na timeline: dentro dele,
	// frames de um mesmo lado são emendados em sequência (jitter de rede não
	// vira buraco nem sobreposição); acima dele o lado reancora no relógio de
	// chegada (silêncio real: mute, DTX, perda prolongada ou navegador que só
	// conecta depois do início da chamada).
	recResyncSamples = recSampleRate * 3 / 10 // 300 ms
)

// recordingDir é onde os MP3s finalizados ficam até serem baixados/enviados.
func recordingDir() string {
	return envStr("WACALLS_RECORDING_DIR", filepath.Join(os.TempDir(), "wacalls-recordings"))
}

type recSide int

const (
	sidePeer recSide = iota
	sideBrowser
)

type recFrame struct {
	side recSide
	// at = tempo decorrido desde o início da gravação até a chegada do frame.
	at  time.Duration
	pcm []float32
}

// callRecorder acumula e mixa o áudio de uma chamada. Os writes (hot path de
// mídia) só copiam o frame e fazem um send não-bloqueante; toda a mixagem roda
// numa única goroutine, então o buffer mixado não precisa de lock.
type callRecorder struct {
	callID string
	start  time.Time
	log    *slog.Logger

	frames chan recFrame
	mixed  []float32

	// Posicionamento na timeline (só a goroutine de mixagem toca nisso): cada
	// lado tem um cursor de amostras que avança com o próprio áudio, então o
	// stream é emendado contínuo e o jitter de chegada não abre buracos nem
	// sobrepõe frames do mesmo lado. O offset desconta o setup/toque anterior
	// ao primeiro frame gravado — a duração do MP3 passa a bater com a da
	// conversa de fato.
	cursors   [2]int
	cursorSet [2]bool
	offset    int
	offsetSet bool

	// sendMu protege frames contra "send em canal fechado": writes tomam RLock
	// (concorrentes), o fechamento toma Lock (exclusivo) e marca closed.
	sendMu sync.RWMutex
	closed bool

	finishOnce sync.Once
	doneMix    chan struct{}

	finishedPath string
	finishedSecs int
	finishedOK   bool

	// Vídeo do interlocutor (opt-in: record_video). As unidades H264 (Annex B)
	// vão para um arquivo temporário por uma goroutine própria; no fim o ffmpeg
	// junta com o áudio mixado num MP4 sem recodificar o vídeo.
	video        bool
	vidCh        chan recVideo
	vidDone      chan struct{}
	vidPath      string
	vidN         int
	vidFirst     time.Duration
	vidLast      time.Duration
	vidKeySeen   bool
	finishedMP4  string
	finishedMP4N int64
}

type recVideo struct {
	at time.Duration
	au []byte
}

func newCallRecorder(callID string, log *slog.Logger, start time.Time) *callRecorder {
	r := &callRecorder{
		callID:  callID,
		start:   start,
		log:     log,
		frames:  make(chan recFrame, recChanCap),
		doneMix: make(chan struct{}),
	}
	go r.mixLoop()
	return r
}

// enableVideo liga a gravação do vídeo do interlocutor. Chamar logo após
// newCallRecorder, antes de chegar mídia.
func (r *callRecorder) enableVideo() {
	if r == nil || r.video {
		return
	}
	r.video = true
	r.vidCh = make(chan recVideo, 256)
	r.vidDone = make(chan struct{})
	go r.videoLoop()
}

// writePeerVideo enfileira uma unidade H264 do interlocutor sem bloquear.
func (r *callRecorder) writePeerVideo(au []byte) {
	if r == nil || !r.video || len(au) == 0 {
		return
	}
	r.pushVideo(time.Since(r.start), au)
}

// pushVideo é o writePeerVideo com o instante explícito (testes).
func (r *callRecorder) pushVideo(at time.Duration, au []byte) {
	cp := make([]byte, len(au))
	copy(cp, au)
	v := recVideo{at: at, au: cp}
	r.sendMu.RLock()
	defer r.sendMu.RUnlock()
	if r.closed {
		return
	}
	select {
	case r.vidCh <- v:
	default: // sobrecarga: descarta (a ligação ao vivo tem prioridade)
	}
}

// videoLoop grava as unidades H264 em disco a partir do 1º quadro-chave.
func (r *callRecorder) videoLoop() {
	defer close(r.vidDone)
	var f *os.File
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	for v := range r.vidCh {
		if !r.vidKeySeen {
			if !h264HasIDR(v.au) {
				continue // sem quadro-chave o começo do vídeo sai corrompido
			}
			r.vidKeySeen = true
		}
		if f == nil {
			dir := recordingDir()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				r.log.Warn("recording video: dir", "err", err)
				for range r.vidCh {
				}
				return
			}
			r.vidPath = filepath.Join(dir, r.callID+".video.h264")
			var err error
			if f, err = os.Create(r.vidPath); err != nil {
				r.log.Warn("recording video: create", "err", err)
				for range r.vidCh {
				}
				return
			}
			r.vidFirst = v.at
		}
		if _, err := f.Write(v.au); err != nil {
			continue
		}
		r.vidLast = v.at
		r.vidN++
	}
}

// h264HasIDR diz se a unidade Annex B tem um NAL IDR (tipo 5) ou SPS (tipo 7).
func h264HasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 {
			j := -1
			if au[i+2] == 1 {
				j = i + 3
			} else if au[i+2] == 0 && i+4 < len(au) && au[i+3] == 1 {
				j = i + 4
			}
			if j >= 0 && j < len(au) {
				if t := au[j] & 0x1f; t == 5 || t == 7 {
					return true
				}
			}
		}
	}
	return false
}

func (r *callRecorder) writePeer(pcm []float32)    { r.write(sidePeer, pcm) }
func (r *callRecorder) writeBrowser(pcm []float32) { r.write(sideBrowser, pcm) }

// write copia o frame (o chamador reaproveita o buffer) e o enfileira sem
// bloquear. Em sobrecarga o frame é descartado — preservar a ligação ao vivo
// tem prioridade sobre a gravação.
func (r *callRecorder) write(side recSide, pcm []float32) {
	if r == nil || len(pcm) == 0 {
		return
	}
	r.pushAudio(side, time.Since(r.start), pcm)
}

// pushAudio é o write com o instante explícito (testes).
func (r *callRecorder) pushAudio(side recSide, at time.Duration, pcm []float32) {
	cp := make([]float32, len(pcm))
	copy(cp, pcm)
	frame := recFrame{side: side, at: at, pcm: cp}
	r.sendMu.RLock()
	defer r.sendMu.RUnlock()
	if r.closed {
		return
	}
	select {
	case r.frames <- frame:
	default:
		// canal cheio: descarta para não segurar o hot path
	}
}

// closeFrames fecha o canal de captura sob lock exclusivo. Idempotente.
func (r *callRecorder) closeFrames() {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	close(r.frames)
	if r.vidCh != nil {
		close(r.vidCh)
	}
}

// mixLoop é a única goroutine que toca em r.mixed.
func (r *callRecorder) mixLoop() {
	defer close(r.doneMix)
	for frame := range r.frames {
		r.place(frame)
	}
}

// place decide ONDE o frame entra na timeline. O relógio de chegada só ancora o
// primeiro frame de cada lado e os casos em que a deriva do cursor passa do
// limiar (silêncio real); no regime normal cada lado é um stream contínuo e os
// frames são emendados em sequência — o mesmo papel do jitter buffer que o
// navegador e o WhatsApp usam na reprodução ao vivo. Posicionar pelo relógio de
// chegada (comportamento anterior) fazia frame atrasado virar buraco de zeros e
// rajada pós-jitter virar soma sobreposta (distorção/clipping) na gravação.
func (r *callRecorder) place(f recFrame) {
	// O instante de chegada cobre o FIM do frame, então recuamos len(pcm)
	// amostras para achar onde ele começa.
	wall := int(f.at.Seconds()*float64(recSampleRate)) - len(f.pcm)
	if wall < 0 {
		wall = 0
	}
	side := int(f.side)
	idx := r.cursors[side]
	drift := wall - idx
	if !r.cursorSet[side] || drift > recResyncSamples || drift < -recResyncSamples {
		idx = wall
		r.cursorSet[side] = true
	}
	r.cursors[side] = idx + len(f.pcm)
	if !r.offsetSet {
		// O primeiro frame gravado define o zero da timeline: o toque/setup
		// antes de haver áudio não entra como silêncio no arquivo.
		r.offset = idx
		r.offsetSet = true
	}
	rel := idx - r.offset
	if rel < 0 {
		rel = 0 // âncora anterior ao zero (jitter na largada): cola no início
	}
	r.mixed = mixFrameInto(r.mixed, rel, f.pcm)
}

// mixFrameInto soma o frame (com clamp) ao buffer na posição dada, crescendo-o
// conforme necessário. A soma existe para mixar os DOIS lados numa trilha mono;
// sobreposição do mesmo lado não acontece mais (cursor sequencial em place).
func mixFrameInto(buf []float32, startIdx int, pcm []float32) []float32 {
	if startIdx < 0 {
		startIdx = 0
	}
	if startIdx >= recMaxSamples {
		return buf
	}
	end := startIdx + len(pcm)
	if end > recMaxSamples {
		end = recMaxSamples
		pcm = pcm[:end-startIdx]
	}
	if end > len(buf) {
		buf = append(buf, make([]float32, end-len(buf))...)
	}
	for i, s := range pcm {
		v := buf[startIdx+i] + s
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		buf[startIdx+i] = v
	}
	return buf
}

// finish fecha a captura, espera a mixagem drenar e encoda o MP3. Idempotente.
func (r *callRecorder) finish() (path string, seconds int, ok bool) {
	r.finishOnce.Do(func() {
		r.closeFrames()
		<-r.doneMix

		seconds := len(r.mixed) / recSampleRate
		if seconds < recMinSeconds || len(r.mixed) == 0 {
			r.finishedOK = false
			return
		}

		dir := recordingDir()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.log.Warn("recording dir create failed", "err", err)
			r.finishedOK = false
			return
		}
		outPath := filepath.Join(dir, r.callID+".mp3")
		if err := encodeMP3(outPath, r.mixed); err != nil {
			r.log.Warn("recording encode failed", "call_id", r.callID, "err", err)
			r.finishedOK = false
			return
		}
		r.finishedPath = outPath
		r.finishedSecs = seconds
		r.finishedOK = true
		r.finishVideo(dir, outPath)
	})
	return r.finishedPath, r.finishedSecs, r.finishedOK
}

// finishVideo junta o vídeo do interlocutor (H264 cru) com o MP3 num MP4. Sem
// recodificar o vídeo: o fps vem da contagem real de quadros e o atraso do 1º
// quadro em relação ao início do áudio entra como -itsoffset.
func (r *callRecorder) finishVideo(dir, mp3 string) {
	if !r.video {
		return
	}
	<-r.vidDone
	if r.vidPath == "" {
		return
	}
	defer os.Remove(r.vidPath)
	span := (r.vidLast - r.vidFirst).Seconds()
	if r.vidN < 10 || span < 1 {
		r.log.Info("recording video: pouco vídeo, só o MP3", "call_id", r.callID, "frames", r.vidN)
		return
	}
	fps := float64(r.vidN-1) / span
	if fps < 1 {
		fps = 1
	} else if fps > 60 {
		fps = 60
	}
	delay := r.vidFirst.Seconds() - float64(r.offset)/recSampleRate
	if delay < 0 {
		delay = 0
	}
	out := filepath.Join(dir, r.callID+".mp4")
	args := []string{"-y", "-fflags", "+genpts", "-r", strconv.FormatFloat(fps, 'f', 3, 64)}
	if delay > 0.05 {
		args = append(args, "-itsoffset", strconv.FormatFloat(delay, 'f', 3, 64))
	}
	args = append(args, "-f", "h264", "-i", r.vidPath, "-i", mp3,
		"-map", "0:v:0", "-map", "1:a:0", "-c:v", "copy", "-c:a", "aac", "-b:a", "64k",
		"-movflags", "+faststart", out)
	cmd := exec.Command("ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		r.log.Warn("recording video: mp4 falhou", "call_id", r.callID, "err", err, "ffmpeg", msg)
		_ = os.Remove(out)
		return
	}
	if st, err := os.Stat(out); err == nil {
		r.finishedMP4, r.finishedMP4N = out, st.Size()
	}
}

// encodeMP3 escreve o PCM float32 mono @ 16 kHz num MP3 via ffmpeg (presente no
// runtime — ver Dockerfile). f32le no stdin evita arquivo intermediário.
func encodeMP3(outPath string, pcm []float32) error {
	cmd := exec.Command("ffmpeg", "-y",
		"-f", "f32le", "-ar", "16000", "-ac", "1", "-i", "pipe:0",
		"-c:a", "libmp3lame", "-q:a", "5", outPath)
	cmd.Stdin = bytes.NewReader(float32ToLE(pcm))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	return cmd.Run()
}

// float32ToLE serializa amostras float32 em little-endian (formato f32le).
func float32ToLE(pcm []float32) []byte {
	buf := make([]byte, len(pcm)*4)
	for i, s := range pcm {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(s))
	}
	return buf
}

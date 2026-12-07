package main

// Motor de gravação de chamada — baseado na contribuição de @Mercantes
// (PR #12, feat/call-recording-webhook). Captura o PCM dos dois lados
// (peer/WhatsApp e navegador), mixa numa trilha mono alinhada no tempo e, ao
// fim da chamada, encoda um MP3. Aqui a gravação é opt-in POR SESSÃO (ver
// Session.recording) e a entrega é via Chatwoot (nota privada) + webhook.

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

	// Vídeo (opt-in: record_video). Cada lado (contato e atendente) grava as
	// unidades H264 (Annex B) num arquivo temporário por uma goroutine própria;
	// no fim o ffmpeg monta o(s) MP4 conforme o formato escolhido.
	video     bool
	vidFormat string
	vids      [2]*recVideoTrack
	videos    []recordedVideo
}

type recVideo struct {
	at time.Duration
	au []byte
}

// Formatos da gravação de vídeo (record_video_format).
const (
	recVideoContact    = "contact"      // A: MP4 com o vídeo do contato + áudio
	recVideoSeparate   = "separate"     // B: um MP4 por lado (contato e atendente)
	recVideoSideBySide = "side_by_side" // C: os dois vídeos lado a lado (recodifica)
)

// normalizeRecVideoFormat devolve um formato válido (vazio/desconhecido = contact).
func normalizeRecVideoFormat(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case recVideoSeparate, "b", "separados":
		return recVideoSeparate
	case recVideoSideBySide, "c", "sidebyside", "lado_a_lado":
		return recVideoSideBySide
	}
	return recVideoContact
}

// recordedVideo é um MP4 pronto para entrega.
type recordedVideo struct {
	Kind  string // contact | agent | side_by_side
	Path  string
	Bytes int64
}

// recVideoTrack é a captura de um lado (contato ou atendente).
type recVideoTrack struct {
	name    string // contact | agent
	ch      chan recVideo
	done    chan struct{}
	path    string
	n       int
	first   time.Duration
	last    time.Duration
	keySeen bool
}

// sanitizeRecordingFileID limpa o callID antes de virar nome de arquivo. O callID vem
// da oferta do WhatsApp (controlado por quem liga): "../" ou "/" nele gravaria
// fora da pasta de gravações. Fica só [A-Za-z0-9_-]; vazio vira "call".
func sanitizeRecordingFileID(id string) string {
	b := make([]byte, 0, len(id))
	for i := 0; i < len(id) && len(b) < 128; i++ {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			b = append(b, c)
		} else {
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		return "call"
	}
	return string(b)
}

func newCallRecorder(callID string, log *slog.Logger, start time.Time) *callRecorder {
	callID = sanitizeRecordingFileID(callID)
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

// enableVideo liga a gravação de vídeo no formato dado. Chamar logo após
// newCallRecorder, antes de chegar mídia.
func (r *callRecorder) enableVideo(format string) {
	if r == nil || r.video {
		return
	}
	r.video = true
	r.vidFormat = normalizeRecVideoFormat(format)
	r.vids[sidePeer] = r.newVideoTrack("contact")
	if r.vidFormat != recVideoContact {
		r.vids[sideBrowser] = r.newVideoTrack("agent")
	}
}

func (r *callRecorder) newVideoTrack(name string) *recVideoTrack {
	t := &recVideoTrack{name: name, ch: make(chan recVideo, 256), done: make(chan struct{})}
	go r.videoLoop(t)
	return t
}

// writePeerVideo / writeAgentVideo enfileiram uma unidade H264 sem bloquear.
func (r *callRecorder) writePeerVideo(au []byte) {
	if r == nil || !r.video {
		return
	}
	r.pushVideo(sidePeer, time.Since(r.start), au)
}

func (r *callRecorder) writeAgentVideo(au []byte) {
	if r == nil || !r.video {
		return
	}
	r.pushVideo(sideBrowser, time.Since(r.start), au)
}

// pushVideo é o write com o lado e o instante explícitos (testes).
func (r *callRecorder) pushVideo(side recSide, at time.Duration, au []byte) {
	t := r.vids[side]
	if t == nil || len(au) == 0 {
		return
	}
	cp := make([]byte, len(au))
	copy(cp, au)
	r.sendMu.RLock()
	defer r.sendMu.RUnlock()
	if r.closed {
		return
	}
	select {
	case t.ch <- recVideo{at: at, au: cp}:
	default: // sobrecarga: descarta (a ligação ao vivo tem prioridade)
	}
}

// videoLoop grava as unidades H264 de um lado em disco a partir do 1º
// quadro-chave (sem ele o começo sai corrompido).
func (r *callRecorder) videoLoop(t *recVideoTrack) {
	defer close(t.done)
	var f *os.File
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	drain := func() {
		for range t.ch {
		}
	}
	for v := range t.ch {
		if !t.keySeen {
			if !h264HasIDR(v.au) {
				continue
			}
			t.keySeen = true
		}
		if f == nil {
			dir := recordingDir()
			if err := os.MkdirAll(dir, 0o755); err != nil {
				r.log.Warn("recording video: dir", "err", err)
				drain()
				return
			}
			t.path = filepath.Join(dir, r.callID+"."+t.name+".h264")
			var err error
			if f, err = os.Create(t.path); err != nil {
				r.log.Warn("recording video: create", "err", err)
				t.path = ""
				drain()
				return
			}
			t.first = v.at
		}
		if _, err := f.Write(v.au); err != nil {
			continue
		}
		t.last = v.at
		t.n++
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
	for _, t := range r.vids {
		if t != nil {
			close(t.ch)
		}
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

// finishVideo monta o(s) MP4 no formato escolhido e apaga os H264 crus. A e B
// não recodificam (só empacotam o H264 com o áudio); C recodifica (hstack).
func (r *callRecorder) finishVideo(dir, mp3 string) {
	if !r.video {
		return
	}
	var ok []*recVideoTrack
	for _, t := range r.vids {
		if t == nil {
			continue
		}
		<-t.done
		if t.path == "" {
			continue
		}
		defer os.Remove(t.path)
		if t.n < 10 || (t.last-t.first).Seconds() < 1 {
			r.log.Info("recording video: pouco vídeo", "call_id", r.callID, "lado", t.name, "frames", t.n)
			continue
		}
		ok = append(ok, t)
	}
	if len(ok) == 0 {
		return
	}
	audioZero := float64(r.offset) / recSampleRate
	byName := map[string]*recVideoTrack{}
	for _, t := range ok {
		byName[t.name] = t
	}
	switch {
	case r.vidFormat == recVideoSideBySide && byName["contact"] != nil && byName["agent"] != nil:
		out := filepath.Join(dir, r.callID+".mp4")
		if r.muxSideBySide(out, byName["contact"], byName["agent"], mp3, audioZero) {
			r.addVideo("side_by_side", out)
			return
		}
		// falhou a composição: entrega ao menos o do contato
		fallthrough
	case r.vidFormat == recVideoContact || r.vidFormat == recVideoSideBySide:
		if t := byName["contact"]; t != nil {
			out := filepath.Join(dir, r.callID+".mp4")
			if r.muxCopy(out, t, mp3, audioZero) {
				r.addVideo("contact", out)
			}
		} else if t := byName["agent"]; t != nil { // só o atendente tinha vídeo
			out := filepath.Join(dir, r.callID+".mp4")
			if r.muxCopy(out, t, mp3, audioZero) {
				r.addVideo("agent", out)
			}
		}
	default: // separate
		for _, t := range ok {
			out := filepath.Join(dir, r.callID+"."+t.name+".mp4")
			if t.name == "contact" {
				out = filepath.Join(dir, r.callID+".mp4")
			}
			if r.muxCopy(out, t, mp3, audioZero) {
				r.addVideo(t.name, out)
			}
		}
	}
}

func (r *callRecorder) addVideo(kind, path string) {
	if st, err := os.Stat(path); err == nil {
		r.videos = append(r.videos, recordedVideo{Kind: kind, Path: path, Bytes: st.Size()})
	}
}

// trackRate devolve o fps real da captura e o atraso do 1º quadro em relação
// ao início do áudio.
func trackRate(t *recVideoTrack, audioZero float64) (fps, delay float64) {
	fps = float64(t.n-1) / (t.last - t.first).Seconds()
	if fps < 1 {
		fps = 1
	} else if fps > 60 {
		fps = 60
	}
	delay = t.first.Seconds() - audioZero
	if delay < 0 {
		delay = 0
	}
	return fps, delay
}

func videoInputArgs(t *recVideoTrack, audioZero float64) []string {
	fps, delay := trackRate(t, audioZero)
	args := []string{"-fflags", "+genpts", "-r", strconv.FormatFloat(fps, 'f', 3, 64)}
	if delay > 0.05 {
		args = append(args, "-itsoffset", strconv.FormatFloat(delay, 'f', 3, 64))
	}
	return append(args, "-f", "h264", "-i", t.path)
}

// muxCopy: H264 de um lado + MP3 → MP4, sem recodificar o vídeo (A e B).
func (r *callRecorder) muxCopy(out string, t *recVideoTrack, mp3 string, audioZero float64) bool {
	args := append([]string{"-y"}, videoInputArgs(t, audioZero)...)
	args = append(args, "-i", mp3, "-map", "0:v:0", "-map", "1:a:0",
		"-c:v", "copy", "-c:a", "aac", "-b:a", "64k", "-movflags", "+faststart", out)
	return r.runFFmpeg(out, args)
}

// muxSideBySide: contato à esquerda, atendente à direita (240 px de altura cada),
// recodificado em H264 (C). Cada lado entra na timeline pelo próprio atraso
// (setpts) e a saída tem a duração do áudio (-t) — sem isso o ffmpeg chegou a
// gerar quadros sem fim e passar de 3 GB de RAM.
func (r *callRecorder) muxSideBySide(out string, contact, agent *recVideoTrack, mp3 string, audioZero float64) bool {
	cfps, cdelay := trackRate(contact, audioZero)
	afps, adelay := trackRate(agent, audioZero)
	dur := float64(len(r.mixed)) / recSampleRate
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }
	args := []string{"-y",
		"-r", f(cfps), "-f", "h264", "-i", contact.path,
		"-r", f(afps), "-f", "h264", "-i", agent.path,
		"-i", mp3,
		"-filter_complex",
		"[0:v]setpts=PTS-STARTPTS+" + f(cdelay) + "/TB,scale=-2:240,setsar=1[a];" +
			"[1:v]setpts=PTS-STARTPTS+" + f(adelay) + "/TB,scale=-2:240,setsar=1[b];" +
			"[a][b]hstack=inputs=2,format=yuv420p[v]",
		"-map", "[v]", "-map", "2:a:0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "28", "-threads", "1", "-r", "15",
		"-c:a", "aac", "-b:a", "64k", "-t", f(dur), "-movflags", "+faststart", out}
	return r.runFFmpeg(out, args)
}

// Limites de cada ffmpeg da gravação: memória virtual (KB) e tempo. Um comando
// que sai do controle falha sozinho em vez de derrubar a VPS por falta de RAM.
const (
	recFFmpegMemKB   = 1_500_000
	recFFmpegTimeout = 10 * time.Minute
)

func (r *callRecorder) runFFmpeg(out string, args []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), recFFmpegTimeout)
	defer cancel()
	// sh -c 'ulimit -v N; exec ffmpeg "$@"' — o limite vale só para este ffmpeg
	sh := append([]string{"-c", "ulimit -v " + strconv.Itoa(recFFmpegMemKB) + " 2>/dev/null; exec ffmpeg \"$@\"", "ffmpeg"}, args...)
	cmd := exec.CommandContext(ctx, "sh", sh...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		r.log.Warn("recording video: ffmpeg falhou", "call_id", r.callID, "out", filepath.Base(out), "err", err, "ffmpeg", msg)
		_ = os.Remove(out)
		return false
	}
	return true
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

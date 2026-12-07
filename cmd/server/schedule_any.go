package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Agendamento em QUALQUER envio: todo POST /api/sessions/{sid}/messages/* aceita
// "sendAt" (epoch ms/s, ou data ISO 8601 "2026-12-10T09:00:00-03:00") ou
// "delaySeconds". Com hora no futuro, o pedido inteiro (rota + corpo) vai para a
// fila scheduled_messages e a resposta é 202; na hora, o worker repete o pedido
// no mesmo handler (mesma validação e montagem da mensagem). A mídia por URL é
// buscada na hora do envio.

var scheduleRouteRe = regexp.MustCompile(`^/api/sessions/([^/]+)/messages/[^/]+(/[^/]+)?$`)

const (
	scheduleMaxBody   = 16 << 20                  // 16 MB (base64 de mídia)
	scheduleMaxFuture = 366 * 24 * time.Hour      // até 1 ano
	scheduleOffline   = time.Hour                 // sessão fora: tenta por até 1 h
	scheduleRetryWait = 60 * time.Second          // intervalo entre tentativas
	scheduledHeader   = "X-Wacalls-Scheduled-Run" // marca a execução do worker
)

// parseSendAt lê sendAt/delaySeconds do corpo (já decodificado com UseNumber).
// ok=false quando nenhum dos dois veio; err quando vieram inválidos.
func parseSendAt(body map[string]any, now time.Time) (at time.Time, ok bool, err error) {
	if v, has := firstKey(body, "sendAt", "send_at"); has {
		switch x := v.(type) {
		case json.Number:
			n, e := x.Int64()
			if e != nil {
				return time.Time{}, true, errBadSendAt
			}
			return time.UnixMilli(normalizeEpochMillis(n)), true, nil
		case string:
			x = strings.TrimSpace(x)
			if n, e := strconv.ParseInt(x, 10, 64); e == nil {
				return time.UnixMilli(normalizeEpochMillis(n)), true, nil
			}
			for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04"} {
				loc := time.Local
				if t, e := time.ParseInLocation(layout, x, loc); e == nil {
					return t, true, nil
				}
			}
			return time.Time{}, true, errBadSendAt
		default:
			return time.Time{}, true, errBadSendAt
		}
	}
	if v, has := firstKey(body, "delaySeconds", "delay_seconds"); has {
		var secs float64
		switch x := v.(type) {
		case json.Number:
			f, e := x.Float64()
			if e != nil {
				return time.Time{}, true, errBadSendAt
			}
			secs = f
		case string:
			f, e := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if e != nil {
				return time.Time{}, true, errBadSendAt
			}
			secs = f
		default:
			return time.Time{}, true, errBadSendAt
		}
		return now.Add(time.Duration(secs * float64(time.Second))), true, nil
	}
	return time.Time{}, false, nil
}

type scheduleErr string

func (e scheduleErr) Error() string { return string(e) }

const errBadSendAt = scheduleErr("sendAt inválido: use epoch (ms ou s), data ISO 8601 (ex.: 2026-12-10T09:00:00-03:00) ou delaySeconds")

func firstKey(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
				continue
			}
			return v, true
		}
	}
	return nil, false
}

// withSchedule intercepta os envios com hora marcada; o resto passa direto.
func (s *server) withSchedule(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get(scheduledHeader) != "" {
			next.ServeHTTP(w, r)
			return
		}
		m := scheduleRouteRe.FindStringSubmatch(r.URL.Path)
		if m == nil || !strings.Contains(r.Header.Get("Content-Type"), "json") && r.Header.Get("Content-Type") != "" {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, scheduleMaxBody+1))
		r.Body.Close()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// devolve o corpo para o handler normal
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if !bytes.Contains(raw, []byte("sendAt")) && !bytes.Contains(raw, []byte("send_at")) &&
			!bytes.Contains(raw, []byte("delaySeconds")) && !bytes.Contains(raw, []byte("delay_seconds")) {
			next.ServeHTTP(w, r)
			return
		}
		if len(raw) > scheduleMaxBody {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "corpo grande demais para agendar (máx. 16 MB); use mediaUrl em vez de base64"})
			return
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var body map[string]any
		if err := dec.Decode(&body); err != nil {
			next.ServeHTTP(w, r) // o handler responde o erro de JSON
			return
		}
		now := time.Now()
		at, has, perr := parseSendAt(body, now)
		if perr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": perr.Error()})
			return
		}
		if !has || !at.After(now.Add(time.Second)) {
			next.ServeHTTP(w, r) // sem hora ou já vencida: envia agora
			return
		}
		if at.After(now.Add(scheduleMaxFuture)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sendAt no máximo 1 ano à frente"})
			return
		}
		sid := m[1]
		if _, ok := s.sessions.Get(sid); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "sessão não encontrada"})
			return
		}
		for _, k := range []string{"sendAt", "send_at", "delaySeconds", "delay_seconds"} {
			delete(body, k)
		}
		clean, _ := json.Marshal(body)
		to, _ := body["to"].(string)
		if to == "" {
			to, _ = body["chatId"].(string)
		}
		if s.sessions.store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "agendamento exige banco"})
			return
		}
		id, err := s.sessions.store.enqueueScheduledRoute(r.Context(), sid, to, r.URL.Path, clean, at.UnixMilli(), nowMillis())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"scheduled": true, "id": id, "status": "pending",
			"sendAt": at.UnixMilli(), "sendAtIso": at.Format(time.RFC3339), "route": r.URL.Path,
		})
	})
}

func (s *sessionStore) enqueueScheduledRoute(ctx context.Context, sessionID, to, route string, body []byte, sendAt, createdAt int64) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO scheduled_messages (session_id, to_jid, msg, send_at, created_at, route, first_send_at) VALUES ($1,$2,$3,$4,$5,$6,$4) RETURNING id`,
		sessionID, to, body, sendAt, createdAt, route).Scan(&id)
	return id, err
}

// runScheduledRoute repete o pedido agendado no mux interno.
func (s *server) runScheduledRoute(ctx context.Context, row scheduledRow) (int, []byte) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, row.Route, bytes.NewReader(row.Msg))
	if err != nil {
		return http.StatusBadRequest, []byte(err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Id", "scheduler")
	req.Header.Set(scheduledHeader, "1")
	rec := httptest.NewRecorder()
	s.apiMux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

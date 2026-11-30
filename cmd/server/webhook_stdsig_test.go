package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Vetor de referência das bibliotecas oficiais do Standard Webhooks.
func TestStandardWebhookSignatureVector(t *testing.T) {
	got := standardWebhookSignature("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", []byte(`{"test": 2432232314}`))
	if got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Fatalf("assinatura: %s", got)
	}
	if standardWebhookSignature("", "m", "1", nil) != "" {
		t.Fatal("sem secret não assina")
	}
}

func TestStandardWebhookDeliveryRetrySameID(t *testing.T) {
	old := whBackoff
	whBackoff = []time.Duration{0, time.Millisecond, time.Millisecond}
	defer func() { whBackoff = old }()

	var mu sync.Mutex
	var ids []string
	done := make(chan struct{})
	key, _ := base64.StdEncoding.DecodeString("MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		id, ts, sig := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), r.Header.Get("webhook-signature")
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + ts + "." + string(body)))
		want := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if sig != want || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Webhook-Signature") != "" {
			t.Errorf("cabeçalhos errados: sig=%q want=%q", sig, want)
		}
		mu.Lock()
		ids = append(ids, id)
		n := len(ids)
		mu.Unlock()
		if n < 2 {
			w.WriteHeader(500) // força uma retentativa
			return
		}
		w.WriteHeader(204)
		close(done)
	}))
	defer srv.Close()

	d := newTestDeliverer()
	d.deliver(whTarget{session: "s", hook: "h", url: srv.URL, secret: "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", format: webhookFormatStandard}, "message", []byte(`{"a":1}`))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("entrega não chegou")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 2 || ids[0] != ids[1] || !strings.HasPrefix(ids[0], "msg_") {
		t.Fatalf("webhook-id deveria repetir na retentativa: %v", ids)
	}
}

func TestWebhookIgnoreFromMeAndFormatInput(t *testing.T) {
	h := WebhookTarget{URL: "http://x", IgnoreFromMe: true}
	if h.wants("message", map[string]any{"fromMe": true}) {
		t.Fatal("fromMe deveria ser ignorada")
	}
	if !h.wants("message", map[string]any{"fromMe": false}) || !h.wants("call", map[string]any{"fromMe": true}) {
		t.Fatal("só message fromMe é filtrada")
	}
	bad := "xyz"
	if (webhookInput{SignatureFormat: &bad}).validate() == nil {
		t.Fatal("formato inválido deveria falhar")
	}
	f, yes := "standard-webhooks", true
	var tg WebhookTarget
	webhookInput{SignatureFormat: &f, IgnoreFromMe: &yes}.apply(&tg, false)
	v := tg.view()
	if v["signatureFormat"] != "standard-webhooks" || v["ignoreFromMe"] != true {
		t.Fatalf("view: %v", v)
	}
	def := "default"
	webhookInput{SignatureFormat: &def}.apply(&tg, false)
	if tg.SignatureFormat != "" || tg.view()["signatureFormat"] != "default" {
		t.Fatal("default deveria limpar")
	}
}

func TestWebhookBodyFormats(t *testing.T) {
	at := time.Date(2026, 11, 30, 14, 56, 0, 0, time.UTC)
	data := map[string]any{"id": "X", "chat": "5561@s.whatsapp.net", "fromMe": false}
	raw, _ := webhookBody(webhookFormatStandard, "S1", "message", at, data)
	var std map[string]any
	_ = json.Unmarshal(raw, &std)
	d, _ := std["data"].(map[string]any)
	if len(std) != 3 || std["type"] != "message" || std["timestamp"] != "2026-11-30T14:56:00Z" || d["session"] != "S1" || d["id"] != "X" {
		t.Fatalf("envelope standard: %s", raw)
	}
	if _, ok := data["session"]; ok {
		t.Fatal("não pode alterar o data original (vai para outros webhooks)")
	}
	raw, _ = webhookBody("", "S1", "message", at, data)
	var def map[string]any
	_ = json.Unmarshal(raw, &def)
	if def["event"] != "message" || def["session"] != "S1" || def["timestamp"] != float64(at.UnixMilli()) || def["type"] != nil {
		t.Fatalf("default mudou: %s", raw)
	}
	type st struct {
		A int `json:"a"`
	}
	raw, _ = webhookBody(webhookFormatStandard, "S1", "x", at, st{A: 1})
	if !strings.Contains(string(raw), `"a":1`) || !strings.Contains(string(raw), `"session":"S1"`) {
		t.Fatalf("struct: %s", raw)
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]*$`).MatchString("msg_" + whNewID()) {
		t.Fatal("webhook-id fora do padrão")
	}
}

func TestTestWebhookReturnsReceiverBody(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"corpo inválido"}`))
	}))
	defer srv.Close()
	sess := &Session{id: "S9", webhooks: []WebhookTarget{{ID: "h1", URL: srv.URL, SignatureFormat: webhookFormatStandard, Secret: "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"}}}
	sv := &server{}
	req := httptest.NewRequest("POST", "/api/sessions/S9/webhooks/h1/test", nil)
	req.SetPathValue("sid", "S9")
	req.SetPathValue("wid", "h1")
	rec := httptest.NewRecorder()
	sv.testWebhookFor(rec, req, sess)
	var res map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	resp, _ := res["response"].(map[string]any)
	if res["ok"] != false || res["status"] != float64(400) || resp["error"] != "corpo inválido" {
		t.Fatalf("resposta do teste: %s", rec.Body.String())
	}
	if got["type"] != "test" || got["data"].(map[string]any)["session"] != "S9" {
		t.Fatalf("receptor recebeu: %v", got)
	}
}

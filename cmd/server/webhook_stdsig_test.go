package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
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

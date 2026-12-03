package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.mau.fi/whatsmeow/types"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestInteractiveSummary(t *testing.T) {
	btn := &waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{ContentText: proto.String("Escolha"), FooterText: proto.String("rod"), Buttons: []*waE2E.ButtonsMessage_Button{{ButtonID: proto.String("a"), ButtonText: &waE2E.ButtonsMessage_Button_ButtonText{DisplayText: proto.String("Sim")}}}}}}}
	if got := interactiveSummary(btn); got != "Escolha\nrod\n🔘 Sim" {
		t.Fatalf("botões: %q", got)
	}
	lst := &waE2E.Message{ListMessage: &waE2E.ListMessage{Title: proto.String("T"), Description: proto.String("Desc"), ButtonText: proto.String("Ver"),
		Sections: []*waE2E.ListMessage_Section{{Title: proto.String("S1"), Rows: []*waE2E.ListMessage_Row{{Title: proto.String("Op1")}}}}}}
	if got := interactiveSummary(lst); got != "T\nDesc\n📋 Ver\n*S1*\n• Op1" {
		t.Fatalf("lista: %q", got)
	}
	if interactiveSummary(&waE2E.Message{Conversation: proto.String("oi")}) != "" {
		t.Fatal("texto simples não é interativo")
	}
}

// Sem Chatwoot configurado o espelhamento é no-op (não pode derrubar o envio).
func TestChatwootMirrorAPINoConfig(t *testing.T) {
	s := &Session{}
	s.chatwootMirrorAPI(types.NewJID("5561999998888", types.DefaultUserServer), "X", 0, &waE2E.Message{Conversation: proto.String("oi")})
}

// Nota privada sem ticket aberto usa o último ticket (resolvido) da inbox; a
// mensagem normal continua abrindo um novo.
func TestEnsureConversationReuseLast(t *testing.T) {
	created := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"payload":[
				{"id":10,"inbox_id":130,"status":"resolved","last_activity_at":100},
				{"id":12,"inbox_id":130,"status":"resolved","last_activity_at":300},
				{"id":99,"inbox_id":7,"status":"resolved","last_activity_at":900}]}`))
			return
		}
		created++
		_, _ = w.Write([]byte(`{"id":50}`))
	}))
	defer srv.Close()
	cfg := ChatwootConfig{URL: srv.URL, AccountID: 1, AccountToken: "x", InboxID: 130}
	if id, err := cfg.ensureConversationOpt(1, "s", true); err != nil || id != 12 || created != 0 {
		t.Fatalf("nota: id=%d err=%v created=%d (quer 12, sem criar)", id, err, created)
	}
	if id, err := cfg.ensureConversationOpt(1, "s", false); err != nil || id != 50 || created != 1 {
		t.Fatalf("mensagem: id=%d err=%v created=%d (quer nova 50)", id, err, created)
	}
}

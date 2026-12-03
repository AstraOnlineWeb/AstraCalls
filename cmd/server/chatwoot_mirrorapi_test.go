package main

import (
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

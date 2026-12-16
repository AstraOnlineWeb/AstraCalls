package main

import (
	"log/slog"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestConfigureClientEnablesPhoneResend(t *testing.T) {
	cli := whatsmeow.NewClient(&store.Device{}, nil)
	configureClient(cli)
	if !cli.AutomaticMessageRerequestFromPhone {
		t.Fatal("AutomaticMessageRerequestFromPhone deveria vir ligado")
	}
}

func TestMarkUnavailableRecoveredClosesPending(t *testing.T) {
	s := &Session{id: "sx", log: slog.Default()}
	txt := &waE2E.Message{Conversation: proto.String("oi")}
	key := "sx|ABC"
	done := make(chan struct{})
	unavailablePending.Store(key, done)
	s.markUnavailableRecovered(&events.Message{Info: types.MessageInfo{ID: "OUTRA"}, Message: txt})
	select {
	case <-done:
		t.Fatal("ID diferente não pode encerrar a espera")
	default:
	}
	s.markUnavailableRecovered(&events.Message{Info: types.MessageInfo{ID: "ABC"}, UnavailableRequestID: "REQ", Message: txt})
	select {
	case <-done:
	default:
		t.Fatal("mensagem recuperada deveria encerrar a espera")
	}
	if _, ok := unavailablePending.Load(key); ok {
		t.Fatal("pendência deveria sair do mapa")
	}
	// segunda entrega do mesmo ID não pode dar panic (close duplo)
	s.markUnavailableRecovered(&events.Message{Info: types.MessageInfo{ID: "ABC"}, Message: txt})
}

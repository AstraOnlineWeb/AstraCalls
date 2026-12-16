package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func resendEvt(id, reqID string, msg *waE2E.Message) *events.Message {
	return &events.Message{Info: types.MessageInfo{ID: id}, UnavailableRequestID: reqID, Message: msg}
}

func TestAlreadyDelivered(t *testing.T) {
	text := &waE2E.Message{Conversation: proto.String("oi")}
	key := &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{GroupID: proto.String("g")}}
	type step struct {
		req  string
		msg  *waE2E.Message
		drop bool
	}
	for name, steps := range map[string][]step{
		"remetente e depois celular (caso real)": {{"", text, false}, {"REQ", text, true}},
		"celular e depois remetente":             {{"REQ", text, false}, {"", text, true}},
		"celular responde duas vezes":            {{"REQ", text, false}, {"REQ", text, true}},
		"grupo: chave e conteúdo":                {{"", key, false}, {"", text, false}, {"REQ", text, true}},
		"sem celular não descarta":               {{"", text, false}, {"", text, false}},
	} {
		s := &Session{id: "dd-" + name, log: slog.Default()}
		for i, st := range steps {
			if got := s.alreadyDelivered(resendEvt("ID1", st.req, st.msg)); got != st.drop {
				t.Errorf("%s: passo %d descartou=%v, quero %v", name, i, got, st.drop)
			}
		}
		if s.alreadyDelivered(resendEvt("ID2", "REQ", text)) {
			t.Errorf("%s: outro ID não pode ser descartado", name)
		}
	}
}

func TestDeliveredMemoExpires(t *testing.T) {
	d := &deliveredMemo{seen: map[string]deliveredEntry{}}
	now := time.Now()
	d.duplicate("a", false, now)
	if d.duplicate("a", true, now.Add(deliveredTTL+2*time.Hour)) || len(d.seen) != 1 {
		t.Fatalf("entrada vencida não deveria contar: %v", d.seen)
	}
}

// Só a chave do grupo não encerra a espera do aviso de 90 s; o conteúdo encerra.
func TestRecoveredNeedsContent(t *testing.T) {
	s := &Session{id: "rc", log: slog.Default()}
	unavailablePending.Store("rc|X", make(chan struct{}))
	s.markUnavailableRecovered(resendEvt("X", "", &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}}))
	if _, ok := unavailablePending.Load("rc|X"); !ok {
		t.Fatal("a chave sozinha encerrou a espera")
	}
	s.markUnavailableRecovered(resendEvt("X", "", &waE2E.Message{Conversation: proto.String("oi")}))
	if _, ok := unavailablePending.Load("rc|X"); ok {
		t.Fatal("o conteúdo deveria encerrar a espera")
	}
}

// Mensagens simultâneas de um contato novo: um contato e uma conversa só.
func TestEnsureTicketConcurrent(t *testing.T) {
	var mu sync.Mutex
	contacts, convs := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		nc, nv := contacts, convs
		mu.Unlock()
		time.Sleep(5 * time.Millisecond) // janela da corrida
		w.Header().Set("Content-Type", "application/json")
		ci := []any{map[string]any{"source_id": "src", "inbox": map[string]any{"id": 130}}}
		contact := map[string]any{"id": 7, "identifier": "5511999998888@s.whatsapp.net", "phone_number": "+5511999998888", "contact_inboxes": ci}
		out := map[string]any{"payload": []any{}}
		switch {
		case strings.HasSuffix(r.URL.Path, "/contacts/search"):
			if nc > 0 {
				out["payload"] = []any{contact}
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/conversations"):
			if nv > 0 {
				out["payload"] = []any{map[string]any{"id": 50, "inbox_id": 130, "status": "open"}}
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/contacts"):
			mu.Lock()
			contacts++
			mu.Unlock()
			out["payload"] = map[string]any{"contact": contact, "contact_inbox": ci[0]}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/conversations"):
			mu.Lock()
			convs++
			n := convs
			mu.Unlock()
			out = map[string]any{"id": 49 + n}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	cfg := ChatwootConfig{URL: srv.URL, AccountID: 1, AccountToken: "x", InboxID: 130}
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, id, err := cfg.ensureTicket("5511999998888@s.whatsapp.net", "5511999998888", "Tathy", "", false)
			if err != nil || id != 50 {
				errs <- fmt.Errorf("id=%d err=%v", id, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if contacts != 1 || convs != 1 {
		t.Fatalf("contatos=%d conversas=%d, quero 1 e 1", contacts, convs)
	}
}

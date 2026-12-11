package main

import (
	"net/http/httptest"
	"testing"
)

// #25: chave de sessão no painel/API só alcança a própria sessão.
func TestSessionKeyAllowed(t *testing.T) {
	cases := []struct {
		method, path string
		ro, want     bool
	}{
		{"GET", "/api/sessions", false, true},
		{"GET", "/api/config", false, true},
		{"GET", "/api/events", false, true},
		{"POST", "/api/sessions/s1/messages/text", false, true},
		{"POST", "/api/sessions/s1/calls", false, true},
		{"POST", "/api/sessions/s1/pair", false, true},
		{"GET", "/api/sessions/s1/calls", true, true},
		{"POST", "/api/sessions/s1/messages/text", true, false},  // somente leitura
		{"POST", "/api/sessions/s2/messages/text", false, false}, // outra sessão
		{"GET", "/api/sessions/s2", false, false},
		{"DELETE", "/api/sessions/s1", false, false}, // não apaga a sessão
		{"POST", "/api/sessions", false, false},      // não cria sessão
		{"POST", "/api/sessions/s1/mcp-keys", false, false},
		{"GET", "/api/chatwoot/config", false, false},
		{"GET", "/api/sessions/s1x/calls", false, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := sessionKeyAllowed(r, "s1", c.ro); got != c.want {
			t.Errorf("%s %s ro=%v: %v, esperava %v", c.method, c.path, c.ro, got, c.want)
		}
	}
}

// O painel preso a uma sessão não recebe eventos (nem QR) de outra sessão.
func TestOnlySessionSubscriberScope(t *testing.T) {
	b := NewBroker()
	only := &subscriber{onlySession: "s1", ch: make(chan []byte, 32)}
	b.subs[only] = struct{}{}
	admin := b.subscribe("painel", 0)

	b.emitSessionQR("s2", "QR-DA-OUTRA")
	b.emitIncoming("s2", "c2", "x@lid", "55", "", false)
	if got := drain(only); len(got) != 0 {
		t.Fatalf("sessão presa recebeu evento de outra sessão: %v", got)
	}
	if !hasType(drain(admin), "incoming") {
		t.Fatal("painel admin deveria continuar recebendo tudo")
	}
	b.emitIncoming("s1", "c1", "x@lid", "55", "", false)
	if !hasType(drain(only), "incoming") {
		t.Fatal("sessão presa deveria receber os próprios eventos")
	}
	list := sessionListFor(only, []SessionInfo{{ID: "s1"}, {ID: "s2"}}, map[string]sessionScope{"s1": {sid: "s1"}, "s2": {sid: "s2"}})
	if ss := list["sessions"].([]SessionInfo); len(ss) != 1 || ss[0].ID != "s1" {
		t.Fatalf("lista deveria ter só s1: %v", ss)
	}
}

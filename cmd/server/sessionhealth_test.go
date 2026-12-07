package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
)

func TestCountCompanions(t *testing.T) {
	devs := []types.JID{
		{User: "5561", Server: types.DefaultUserServer, Device: 0},
		{User: "5561", Server: types.DefaultUserServer, Device: 3},
		{User: "5561", Server: types.DefaultUserServer, Device: 7},
		{User: "5561", Server: types.DefaultUserServer, Device: 7},
	}
	if n := countCompanions(devs); n != 2 {
		t.Fatalf("got %d want 2", n)
	}
}

func TestSessionWarningsDevices(t *testing.T) {
	s := &Session{}
	for n, want := range map[int]string{-1: "", 3: "", 4: "warn", 5: "error"} {
		s.healthState().linkedDevices = n
		ws := s.warnings()
		got := ""
		if len(ws) == 1 && ws[0].Code == "devices_limit" {
			got = ws[0].Level
		}
		if got != want {
			t.Errorf("n=%d: got %q want %q (%v)", n, got, want, ws)
		}
	}
	s.healthState().linkedDevices = 2
	s.healthState().ageCheckpoint = true
	if ws := s.warnings(); len(ws) != 1 || ws[0].Code != "age_checkpoint" {
		t.Fatalf("aviso de idade ausente: %v", ws)
	}
}

func TestZombieDecision(t *testing.T) {
	now := time.Now()
	h := time.Hour
	cases := []struct {
		name              string
		last, fix         time.Time
		connected, inCall bool
		want              bool
	}{
		{"recebeu há pouco", now.Add(-10 * time.Minute), time.Time{}, true, false, false},
		{"silêncio longo", now.Add(-2 * h), time.Time{}, true, false, true},
		{"em ligação", now.Add(-2 * h), time.Time{}, true, true, false},
		{"desconectada", now.Add(-2 * h), time.Time{}, false, false, false},
		{"reconectou há pouco", now.Add(-2 * h), now.Add(-10 * time.Minute), true, false, false},
		{"reconectou há muito", now.Add(-2 * h), now.Add(-2 * h), true, false, true},
	}
	for _, c := range cases {
		if got := zombieDecision(now, c.last, c.fix, h, c.connected, c.inCall); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	if zombieDecision(now, now.Add(-5*h), time.Time{}, 0, true, false) {
		t.Error("vigia desligado não deveria reconectar")
	}
}

func TestParseSendAt(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	dec := func(s string) map[string]any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var m map[string]any
		_ = d.Decode(&m)
		return m
	}
	at, ok, err := parseSendAt(dec(`{"sendAt": 1797000000000}`), now)
	if !ok || err != nil || at.UnixMilli() != 1797000000000 {
		t.Fatalf("ms: %v %v %v", at, ok, err)
	}
	at, _, _ = parseSendAt(dec(`{"sendAt": 1797000000}`), now)
	if at.UnixMilli() != 1797000000000 {
		t.Fatalf("segundos: %v", at)
	}
	at, ok, err = parseSendAt(dec(`{"sendAt": "2026-12-10T09:00:00-03:00"}`), now)
	if !ok || err != nil || !at.Equal(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("iso: %v %v", at, err)
	}
	at, ok, _ = parseSendAt(dec(`{"delaySeconds": 90}`), now)
	if !ok || !at.Equal(now.Add(90*time.Second)) {
		t.Fatalf("delay: %v", at)
	}
	if _, ok, _ := parseSendAt(dec(`{"text":"oi"}`), now); ok {
		t.Fatal("sem sendAt deveria ser ok=false")
	}
	if _, ok, _ := parseSendAt(dec(`{"sendAt":""}`), now); ok {
		t.Fatal("sendAt vazio deveria ser ignorado")
	}
	if _, _, err := parseSendAt(dec(`{"sendAt":"amanhã"}`), now); err == nil {
		t.Fatal("texto inválido deveria dar erro")
	}
	if !scheduleRouteRe.MatchString("/api/sessions/abc/messages/text") || scheduleRouteRe.MatchString("/api/sessions/abc/chatwoot") {
		t.Fatal("regex de rota")
	}
}

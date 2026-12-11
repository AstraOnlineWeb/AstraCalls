package call

import (
	"testing"
	"wacalls/internal/voip/core"
)

func TestBuildRelayConfigs(t *testing.T) {
	endpoints := []core.RelayEndpoint{

		{IP: "1.1.1.1", Protocol: 0, Key: "k1", RawToken: []byte{1}, RelayName: "relay-a", RelayID: 7, AuthTokenID: "a1"},

		{IP: "1.1.1.1", Protocol: 0, Key: "k1b", RawToken: []byte{2}, RelayName: "relay-a-dup"},

		{IP: "2.2.2.2", Protocol: 1, Key: "k2", RawToken: []byte{3}},

		{IP: "3.3.3.3", Protocol: 0, Key: "", RawToken: []byte{4}},

		{IP: "4.4.4.4", Protocol: 0, Key: "k4", RawToken: nil},

		{IP: "5.5.5.5", Protocol: 0, Key: "k5", RawToken: []byte{5}, RelayName: ""},
	}

	got := buildRelayConfigs(endpoints)

	if len(got) != 2 {
		t.Fatalf("expected 2 usable configs, got %d: %+v", len(got), got)
	}
	if got[0].IP != "1.1.1.1" || got[0].Name != "relay-a" || got[0].Port != 3478 {
		t.Errorf("first config wrong: %+v", got[0])
	}
	if got[0].RelayID != 7 || got[0].AuthTokenID != "a1" || got[0].Key != "k1" {
		t.Errorf("first config fields not mapped: %+v", got[0])
	}
	if got[1].IP != "5.5.5.5" || got[1].Name != "5.5.5.5" {
		t.Errorf("expected name fallback to IP for second config: %+v", got[1])
	}
}

func TestBuildRelayConfigsEmpty(t *testing.T) {
	if got := buildRelayConfigs(nil); got != nil {
		t.Errorf("expected nil for no endpoints, got %+v", got)
	}
}

// #60: relé FNA da operadora vem com porta 3480 no te2; não pode virar 3478.
func TestBuildRelayConfigsKeepsAnnouncedPort(t *testing.T) {
	got := buildRelayConfigs([]core.RelayEndpoint{
		{IP: "10.0.0.1", Port: 3480, Key: "fna", RawToken: []byte{1}, RelayName: "fna"},
		{IP: "10.0.0.2", Port: 3478, Key: "meta", RawToken: []byte{2}, RelayName: "meta"},
		{IP: "10.0.0.3", Key: "noport", RawToken: []byte{3}, RelayName: "noport"},
	})
	want := map[string]int{"fna": 3480, "meta": 3478, "noport": 3478}
	if len(got) != 3 {
		t.Fatalf("esperava 3 relays, veio %d", len(got))
	}
	for _, r := range got {
		if r.Port != want[r.Name] {
			t.Errorf("%s: porta %d, esperava %d", r.Name, r.Port, want[r.Name])
		}
	}
}

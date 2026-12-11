package main

import (
	"testing"
	"time"
)

// #40: lista de IPs permitidos no gateway SIP.
func TestSIPAllowList(t *testing.T) {
	now := time.Now()
	if !parseSIPAllowList("").allowed("31.7.60.66", nil, now) {
		t.Fatal("lista vazia deve aceitar tudo (comportamento antigo)")
	}
	l := parseSIPAllowList("159.65.164.237, 200.10.0.0/24 ,lixo")
	cases := map[string]bool{
		"159.65.164.237":    true,
		"200.10.0.77":       true,
		"200.10.1.1":        false,
		"31.7.60.66":        false,
		"::ffff:200.10.0.5": true,
		"não-é-ip":          false,
	}
	for ip, want := range cases {
		if got := l.allowed(ip, nil, now); got != want {
			t.Errorf("%s: %v, esperava %v", ip, got, want)
		}
	}
	// PBX externo (modelo 2) é liberado pela checagem extra, com cache
	calls := 0
	ext := func(ip string) bool { calls++; return ip == "45.1.1.1" }
	if !l.allowed("45.1.1.1", ext, now) || !l.allowed("45.1.1.1", ext, now) {
		t.Fatal("PBX externo deveria passar")
	}
	if l.allowed("9.9.9.9", ext, now) || l.allowed("9.9.9.9", ext, now) {
		t.Fatal("scanner não deveria passar")
	}
	if calls != 2 {
		t.Fatalf("checagem extra deveria ficar em cache: %d chamadas", calls)
	}
	if !l.allowed("45.1.1.1", ext, now.Add(sipAllowCacheTTL+time.Second)) || calls != 3 {
		t.Fatal("cache deveria expirar")
	}
}

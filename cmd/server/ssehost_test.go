package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// #43: o listener do Chatwoot (sem Origin) informa a URL em ?chatwootUrl=.
func TestSSEHost(t *testing.T) {
	known := func(u string) string {
		if strings.Contains(u, "chat.b.com") {
			return "chat.b.com"
		}
		if strings.Contains(u, "chat.a.com") {
			return "chat.a.com"
		}
		return ""
	}
	r := httptest.NewRequest("GET", "/api/events?accountId=1&chatwootUrl=https://chat.b.com", nil)
	if got := sseHost(r, known); got != "chat.b.com" {
		t.Fatalf("chatwootUrl: %q", got)
	}
	r = httptest.NewRequest("GET", "/api/events?accountId=1", nil)
	r.Header.Set("Origin", "https://chat.a.com")
	if got := sseHost(r, known); got != "chat.a.com" {
		t.Fatalf("origin: %q", got)
	}
	r = httptest.NewRequest("GET", "/api/events?accountId=1&chatwootUrl=https://outro.com", nil)
	r.Header.Set("Origin", "https://chat.a.com")
	if got := sseHost(r, known); got != "chat.a.com" {
		t.Fatalf("chatwootUrl desconhecido cai no Origin: %q", got)
	}
}

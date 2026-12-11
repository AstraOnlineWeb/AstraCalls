package main

import (
	"context"
	"net/http"
	"strings"
)

// Chave de SESSÃO no painel e na API (#25). A chave-mestra (WACALLS_API_KEY) abre
// todas as sessões do servidor; numa instância com vários clientes, cada um pode
// usar a chave da própria sessão (as mesmas de "Chaves MCP", prefixo acmcp_),
// que só enxerga e opera aquela sessão: lista filtrada, eventos só dela e rotas
// /api/sessions/{sid}/… do próprio sid. Não cria nem apaga sessão nem gerencia
// chaves. Chave somente leitura: só GET.

type onlySessionKey struct{}

func withOnlySession(r *http.Request, sid string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), onlySessionKey{}, sid))
}

// onlySessionOf devolve a sessão a que a requisição está presa ("" = sem escopo).
func onlySessionOf(r *http.Request) string {
	sid, _ := r.Context().Value(onlySessionKey{}).(string)
	return sid
}

// sessionKeyAllowed diz se a chave da sessão sid pode fazer esta requisição.
func sessionKeyAllowed(r *http.Request, sid string, readOnly bool) bool {
	p, m := r.URL.Path, r.Method
	if readOnly && m != http.MethodGet {
		return false
	}
	switch {
	case m == http.MethodGet && (p == "/api/events" || p == "/api/config" || p == "/api/sessions"):
		return true
	case m == http.MethodPost && p == "/api/calls/register":
		return true
	}
	if sessionIDFromPath(p) != sid || sid == "" {
		return false
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(p, "/api/sessions/"+sid), "/")
	if rest == "" {
		return m == http.MethodGet // não apaga a própria sessão
	}
	seg, _, _ := strings.Cut(rest, "/")
	return seg != "mcp-keys"
}

// withSessionKey atende as requisições com chave de sessão (acmcp_…) direto no
// handler da API, já presas à sessão; as demais seguem para next (withAuth).
func (s *server) withSessionKey(api, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(requestAPIKey(r))
		if !strings.HasPrefix(key, mcpKeyPrefix) || !strings.HasPrefix(r.URL.Path, "/api/") ||
			s.sessions == nil || s.sessions.store == nil {
			next.ServeHTTP(w, r)
			return
		}
		k, ok := s.sessions.store.lookupMCPKey(r.Context(), key)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if !sessionKeyAllowed(r, k.SessionID, k.ReadOnly) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "session_scope_mismatch"})
			return
		}
		api.ServeHTTP(w, withOnlySession(r, k.SessionID))
	})
}

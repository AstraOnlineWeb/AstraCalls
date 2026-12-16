package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Cada aviso de sistema leva um source_id próprio (nunca o do contato), senão o
// Chatwoot que deduplica por source_id descarta do segundo em diante.
func TestChatwootAlertUniqueSourceID(t *testing.T) {
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := map[string]any{"payload": []any{}}
		switch {
		case strings.HasSuffix(r.URL.Path, "/contacts/search"):
			out["payload"] = []any{map[string]any{"id": 7, "identifier": cwSystemContactID,
				"contact_inboxes": []any{map[string]any{"source_id": "src-contato", "inbox": map[string]any{"id": 130}}}}}
		case strings.HasSuffix(r.URL.Path, "/contacts/7/conversations"):
			out["payload"] = []any{map[string]any{"id": 50, "inbox_id": 130, "status": "open"}}
		case strings.HasSuffix(r.URL.Path, "/conversations/50/messages"):
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			id, _ := b["source_id"].(string)
			ids = append(ids, id)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	s := &Session{id: "al", log: slog.Default()}
	s.setChatwoot(ChatwootConfig{URL: srv.URL, AccountID: 1, AccountToken: "x", InboxID: 130})
	s.chatwootAlert("caiu")
	s.chatwootAlert("caiu")
	if len(ids) != 2 || ids[0] == ids[1] || !strings.HasPrefix(ids[0], "alert:") || !strings.HasPrefix(ids[1], "alert:") {
		t.Fatalf("source_ids = %q", ids)
	}
}

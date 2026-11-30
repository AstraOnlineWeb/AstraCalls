package main

import (
	"fmt"
	"sort"
	"strings"
)

// Webhooks pelo MCP e filtro de grupos de ferramentas (?toolsets=).
//
// As ferramentas de webhook operam a sessão da chave (ou a escolhida em
// "session" com a chave-mestra), como as demais. O segredo nunca volta nas
// respostas (a API só devolve hasSecret).
//
// ?toolsets=loja,mensagens na URL do MCP (/mcp ou /api/mcp) expõe só esses
// grupos — um agente de vendas não precisa das 164 ferramentas. Grupos:
// mensagens, extras, status, campanhas, loja, chamadas, grupos, contatos,
// webhooks, admin. list_sessions aparece sempre.

var argWebhookID = pStr("ID do webhook (veja list_webhooks; o principal é \"default\").")

func webhookProps(extra ...any) map[string]any {
	m := mp(
		"name", pStr("Nome para identificar (ex.: n8n)."),
		"url", pStr("URL que recebe os eventos (POST JSON)."),
		"secret", pStr("Segredo para assinar cada entrega (X-Webhook-Signature: sha256=<hex>). Omitir mantém; \"\" remove."),
		"events", pList("Só entrega estes tipos de evento (vazio = todos). Ex.: message, call, receipt."),
		"ignoreGroups", pBool("true = não entrega eventos de grupo."),
		"ignoreFromMe", pBool("true = não entrega mensagens enviadas pela própria conta (evita o agente responder a si mesmo)."),
		"signatureFormat", pEnum("Formato da assinatura: default (X-Webhook-Signature: sha256=<hex>) ou standard-webhooks (webhook-id, webhook-timestamp, webhook-signature v1; secret whsec_...; corpo {type, timestamp ISO, data}).", "default", "standard-webhooks"),
	)
	for i := 0; i+1 < len(extra); i += 2 {
		m[fmt.Sprint(extra[i])] = extra[i+1]
	}
	return m
}

var mcpWebhookRoutes = []mcpRoute{
	{name: "list_webhooks", title: "Listar webhooks", method: "GET", path: "/webhooks",
		desc: "Lista os webhooks da sessão, com estado de entrega (ativo, pausado por falhas)."},
	{name: "create_webhook", title: "Criar webhook", method: "POST", path: "/webhooks",
		desc:  "Cadastra um webhook para receber os eventos da sessão.",
		props: webhookProps(), required: []string{"url"}},
	{name: "update_webhook", title: "Editar webhook", method: "PUT", path: "/webhooks/{wid}",
		desc:  "Altera um webhook (só os campos enviados mudam).",
		props: webhookProps("wid", argWebhookID)},
	{name: "delete_webhook", title: "Apagar webhook", method: "DELETE", path: "/webhooks/{wid}", destructive: true,
		desc: "Remove um webhook.", props: mp("wid", argWebhookID)},
	{name: "test_webhook", title: "Testar webhook", method: "POST", path: "/webhooks/{wid}/test",
		desc: "Envia um evento de teste ao webhook (mesmo formato e assinatura) e devolve o status e o corpo da resposta do receptor.", props: mp("wid", argWebhookID)},
	{name: "get_webhook_status", title: "Saúde dos webhooks", method: "GET", path: "/webhooks/status",
		desc: "Entregas, falhas e pausas dos webhooks da sessão."},
	{name: "list_webhook_dlq", title: "Entregas que falharam", method: "GET", path: "/webhooks/dlq",
		desc: "Lista os eventos que não foram entregues (fila de falhas), para reenviar."},
	{name: "replay_webhook_dlq", title: "Reenviar entrega", method: "POST", path: "/webhooks/dlq/{id}/replay",
		desc: "Reenvia um evento da fila de falhas.", props: mp("id", pStr("ID do item (veja list_webhook_dlq)."))},
	{name: "reenable_webhooks", title: "Reativar webhooks", method: "POST", path: "/webhooks/reenable",
		desc:  "Reativa webhooks pausados por falhas seguidas (sem webhookId = todos).",
		props: mp("webhookId", pStr("Só este webhook (opcional).")), query: []string{"webhookId"}},
}

func init() {
	for _, rt := range mcpWebhookRoutes {
		mcpTools = append(mcpTools, rt.tool())
	}
}

// ---------- grupos ----------

var mcpToolsetNames = []string{"mensagens", "extras", "status", "campanhas", "loja", "chamadas", "grupos", "contatos", "webhooks", "admin"}

// mcpToolsetExplicit: ferramentas cujo grupo não sai do nome.
var mcpToolsetExplicit = map[string][]string{
	"list_sessions":            nil, // sempre visível
	"api_request":              {"admin"},
	"get_send_limit":           {"mensagens", "admin"},
	"get_restriction_status":   {"mensagens", "admin"},
	"check_number":             {"contatos", "mensagens"},
	"set_presence":             {"admin"},
	"subscribe_presence":       {"contatos"},
	"get_profile":              {"admin"},
	"set_profile_status":       {"admin"},
	"get_profile_qr":           {"admin"},
	"get_privacy":              {"admin"},
	"set_privacy":              {"admin"},
	"get_status_privacy":       {"admin"},
	"set_default_disappearing": {"admin"},
	"get_options":              {"admin"},
	"set_options":              {"admin"},
	"get_ab_props":             {"admin"},
	"ask_meta_ai":              {"admin"},
	"broadcast_calls":          {"chamadas"},
	"broadcast_status":         {"chamadas"},
	"fake_call":                {"chamadas"},
	"call_history":             {"chamadas"},
	"get_moh":                  {"chamadas"},
	"set_moh":                  {"chamadas"},
	"send_pix":                 {"loja", "mensagens"},
	"send_product":             {"loja", "mensagens"},
	"send_product_native":      {"loja", "mensagens"},
	"send_catalog":             {"loja", "mensagens"},
	"send_contact":             {"mensagens"},
	"set_chat_disappearing":    {"extras"},
	"new_message_id":           {"extras"},
	"join_group":               {"grupos"},
	"leave_group":              {"grupos"},
	"post_group_status":        {"grupos"},
}

func mcpToolsetsOf(name string) []string {
	if v, ok := mcpToolsetExplicit[name]; ok {
		return v
	}
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(name, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("webhook"):
		return []string{"webhooks", "admin"}
	case has("catalog", "product", "collection", "order"):
		return []string{"loja"}
	case has("call", "consult", "transfer", "pickup", "spy", "spies"):
		return []string{"chamadas"}
	case has("group", "communit", "channel"):
		return []string{"grupos"}
	case has("contact", "blocked", "business", "picture"):
		return []string{"contatos"}
	case strings.HasPrefix(name, "post_status_"):
		return []string{"status"}
	case has("schedule", "blast"):
		return []string{"campanhas"}
	case has("sticker", "ptv", "link_preview", "disappearing", "event", "poll", "form"):
		return []string{"extras"}
	}
	return []string{"mensagens"} // texto, mídia, lista/botões, reação, conversas
}

func (t mcpTool) inToolsets(sets map[string]bool) bool {
	if len(sets) == 0 {
		return true
	}
	groups := mcpToolsetsOf(t.Name)
	if groups == nil {
		return true
	}
	for _, g := range groups {
		if sets[g] {
			return true
		}
	}
	return false
}

// mcpParseToolsets lê "loja,mensagens"; vazio = sem filtro.
func mcpParseToolsets(raw string) (map[string]bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	valid := map[string]bool{}
	for _, n := range mcpToolsetNames {
		valid[n] = true
	}
	out := map[string]bool{}
	var bad []string
	for _, p := range strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if valid[p] {
			out[p] = true
		} else {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		names := append([]string(nil), mcpToolsetNames...)
		sort.Strings(names)
		return nil, fmt.Errorf("toolsets desconhecido(s): %s (válidos: %s)", strings.Join(bad, ", "), strings.Join(names, ", "))
	}
	return out, nil
}

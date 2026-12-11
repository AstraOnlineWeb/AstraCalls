package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/encoding/protojson"
)

// storeMessageEvent persiste uma mensagem recebida (evento do whatsmeow) no
// histórico. Roda em background para não travar o loop de eventos.
func (s *Session) storeMessageEvent(evt *events.Message) {
	if s.mgr.store == nil {
		return
	}
	m := storedMessage{
		ChatJID:   evt.Info.Chat.String(),
		SenderJID: evt.Info.Sender.String(),
		MsgID:     evt.Info.ID,
		FromMe:    evt.Info.IsFromMe,
		Timestamp: evt.Info.Timestamp.UnixMilli(),
		Type:      messageType(evt.Message),
		Body:      messageText(evt.Message),
	}
	if raw, err := protojson.Marshal(evt.Message); err == nil {
		m.Raw = json.RawMessage(raw)
	}
	go func() { _ = s.mgr.store.saveMessage(s.mgr.appCtx, s.id, m) }()
}

// storeHistorySync grava no histórico as mensagens que o WhatsApp manda no
// pareamento (e nas respostas ON_DEMAND), de todas as conversas, inclusive grupos.
// Sem isso só existia o que chegou ao vivo: GET de chats/mensagens e o import sob
// demanda (que ancora na msg mais antiga de cada chat) não enxergavam o passado.
func (s *Session) storeHistorySync(data *waHistorySync.HistorySync) {
	if s.mgr.store == nil || data == nil {
		return
	}
	saved := 0
	for _, conv := range data.GetConversations() {
		chat, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		for _, hm := range conv.GetMessages() {
			wmi := hm.GetMessage()
			if wmi == nil || wmi.GetMessage() == nil {
				continue
			}
			evt, err := s.client.ParseWebMessage(chat, wmi)
			if err != nil || evt.Message == nil {
				continue
			}
			msg := evt.Message
			if inner, viewOnce := unwrapViewOnce(msg); viewOnce {
				msg = inner
			}
			typ := messageType(msg)
			if typ == "unknown" {
				continue // reação, edição, protocolo: não é conteúdo
			}
			m := storedMessage{
				ChatJID:   evt.Info.Chat.String(),
				SenderJID: evt.Info.Sender.String(),
				MsgID:     evt.Info.ID,
				FromMe:    evt.Info.IsFromMe,
				Timestamp: evt.Info.Timestamp.UnixMilli(),
				Type:      typ,
				Body:      messageText(msg),
			}
			if raw, err := protojson.Marshal(msg); err == nil {
				m.Raw = json.RawMessage(raw)
			}
			if s.mgr.store.saveMessage(s.mgr.appCtx, s.id, m) == nil {
				saved++
			}
		}
	}
	if saved > 0 {
		s.log.Info("histórico gravado", "mensagens", saved, "tipo", data.GetSyncType().String(), "chunk", data.GetChunkOrder())
	}
}

// recordOutgoing persiste uma mensagem que ESTE cliente enviou. Só grava
// conteúdo de fato (texto/mídia/etc.); ações como reação, edição e revogação
// caem em type "unknown" e são ignoradas para não poluir o histórico.
func (s *Session) recordOutgoing(chat types.JID, msgID string, ts int64, msg *waE2E.Message) {
	// registra como "enviada por nós pela API" — o espelhamento no Chatwoot usa a
	// origem para decidir se reflete (toggle mirror_api) ou ignora
	s.markSelfSent(msgID, selfSentAPI)
	// o WhatsApp não ecoa o que este aparelho envia: o mirror_api espelha aqui
	go s.chatwootMirrorAPI(chat, msgID, ts, msg)
	typ := messageType(msg)
	if typ == "unknown" {
		return
	}
	sender := chat
	if s.client != nil && s.client.Store != nil && s.client.Store.ID != nil {
		sender = s.client.Store.ID.ToNonAD()
	}
	// webhook "message" também para o que sai pela API (fromMe, source "api"):
	// o WhatsApp não ecoa o envio deste aparelho, então sem isto a integração só
	// via os receipts de um id nunca anunciado (#47).
	if len(s.getWebhooks()) > 0 {
		s.dispatchWebhook("message", s.apiSentPayload(chat, sender, msgID, ts, msg))
	}
	if s.mgr.store == nil {
		return
	}
	m := storedMessage{
		ChatJID:   chat.String(),
		SenderJID: sender.String(),
		MsgID:     msgID,
		FromMe:    true,
		Timestamp: ts,
		Type:      typ,
		Body:      messageText(msg),
	}
	if raw, err := protojson.Marshal(msg); err == nil {
		m.Raw = json.RawMessage(raw)
	}
	go func() { _ = s.mgr.store.saveMessage(s.mgr.appCtx, s.id, m) }()
}

// storedMessage é uma linha da tabela messages.
type storedMessage struct {
	ChatJID   string          `json:"chat"`
	SenderJID string          `json:"sender"`
	MsgID     string          `json:"id"`
	FromMe    bool            `json:"fromMe"`
	Timestamp int64           `json:"timestamp"`
	Type      string          `json:"type"`
	Body      string          `json:"body"`
	Raw       json.RawMessage `json:"raw,omitempty"`
}

// MarshalJSON acrescenta aliases no estilo WAHA (from/chatId) sem remover os
// campos originais (id/body/timestamp/fromMe já coincidem com a WAHA).
func (m storedMessage) MarshalJSON() ([]byte, error) {
	type alias storedMessage
	return json.Marshal(struct {
		alias
		From   string `json:"from"`
		ChatID string `json:"chatId"`
	}{alias(m), waChatIDStr(m.SenderJID), waChatIDStr(m.ChatJID)})
}

// chatOverview resume uma conversa (última mensagem + contagem).
type chatOverview struct {
	ChatJID    string `json:"chat"`
	LastBody   string `json:"lastMessage"`
	LastType   string `json:"lastType"`
	LastTS     int64  `json:"timestamp"`
	Count      int    `json:"count"`
	LastFromMe bool   `json:"lastFromMe"`
	// Name/Phone resolvidos do contato (agenda, push name ou nome comercial) e o
	// LID original quando a conversa veio por LID e foi trocada pelo telefone.
	Name  string `json:"name,omitempty"`
	Phone string `json:"phone,omitempty"`
	LID   string `json:"lid,omitempty"`
}

// MarshalJSON acrescenta o alias id (chatId estilo WAHA).
func (o chatOverview) MarshalJSON() ([]byte, error) {
	type alias chatOverview
	return json.Marshal(struct {
		alias
		ID   string `json:"id"`
		Type string `json:"type"` // individual | group | channel | broadcast
	}{alias(o), waChatIDStr(o.ChatJID), chatKind(o.ChatJID)})
}

// saveMessage persiste (ou atualiza) uma mensagem. Idempotente por (session, chat, msg_id).
func (s *sessionStore) saveMessage(ctx context.Context, sessionID string, m storedMessage) error {
	var raw any
	if len(m.Raw) > 0 {
		raw = []byte(m.Raw)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO messages (session_id, chat_jid, sender_jid, msg_id, from_me, ts, type, body, raw)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (session_id, chat_jid, msg_id) DO UPDATE
			SET body = EXCLUDED.body, type = EXCLUDED.type, raw = EXCLUDED.raw`,
		sessionID, m.ChatJID, m.SenderJID, m.MsgID, m.FromMe, m.Timestamp, m.Type, m.Body, raw)
	return err
}

// findMessage acha uma mensagem pelo ID (usada p/ reconstruir a enquete e votar).
func (s *sessionStore) findMessage(ctx context.Context, sessionID, msgID string) (chatJID, senderJID string, fromMe bool, raw json.RawMessage, err error) {
	var body []byte
	err = s.db.QueryRowContext(ctx,
		`SELECT chat_jid, sender_jid, from_me, raw FROM messages WHERE session_id = $1 AND msg_id = $2 LIMIT 1`,
		sessionID, msgID).Scan(&chatJID, &senderJID, &fromMe, &body)
	if err == nil && len(body) > 0 {
		raw = json.RawMessage(body)
	}
	return
}

// listMessages devolve as mensagens de um chat, mais recentes primeiro.
func (s *sessionStore) listMessages(ctx context.Context, sessionID, chatJID string, limit, offset int, withRaw bool) ([]storedMessage, error) {
	return s.listMessagesIn(ctx, sessionID, []string{chatJID}, limit, offset, withRaw)
}

// listMessagesIn é o listMessages de um contato gravado sob mais de um JID
// (telefone e LID da mesma pessoa).
func (s *sessionStore) listMessagesIn(ctx context.Context, sessionID string, chatJIDs []string, limit, offset int, withRaw bool) ([]storedMessage, error) {
	rawCol := "NULL"
	if withRaw {
		rawCol = "raw"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT chat_jid, sender_jid, msg_id, from_me, ts, type, COALESCE(body, ''), `+rawCol+`
		FROM messages WHERE session_id = $1 AND chat_jid = ANY($2)
		ORDER BY ts DESC LIMIT $3 OFFSET $4`, sessionID, chatJIDs, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

// searchMessages busca por texto no corpo das mensagens (ILIKE, case-insensitive).
// Se chatJID != "", limita ao chat. Mais recentes primeiro.
func (s *sessionStore) searchMessages(ctx context.Context, sessionID, query, chatJID string, limit int) ([]storedMessage, error) {
	like := "%" + query + "%"
	var rows *sql.Rows
	var err error
	if chatJID != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT chat_jid, sender_jid, msg_id, from_me, ts, type, COALESCE(body, ''), NULL
			FROM messages WHERE session_id = $1 AND chat_jid = $2 AND body ILIKE $3
			ORDER BY ts DESC LIMIT $4`, sessionID, chatJID, like, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT chat_jid, sender_jid, msg_id, from_me, ts, type, COALESCE(body, ''), NULL
			FROM messages WHERE session_id = $1 AND body ILIKE $2
			ORDER BY ts DESC LIMIT $3`, sessionID, like, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMessages(rows)
}

func scanMessages(rows *sql.Rows) ([]storedMessage, error) {
	out := []storedMessage{}
	for rows.Next() {
		var m storedMessage
		var raw []byte
		if err := rows.Scan(&m.ChatJID, &m.SenderJID, &m.MsgID, &m.FromMe, &m.Timestamp, &m.Type, &m.Body, &raw); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			m.Raw = json.RawMessage(raw)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// anchorMessage é a mensagem mais antiga conhecida de um chat 1:1 — usada como
// âncora no pedido de HistorySync SOB DEMANDA (pede mensagens mais antigas que ela).
type anchorMessage struct {
	ChatJID string
	MsgID   string
	TS      int64 // epoch ms
	FromMe  bool
}

// oldestPerChat devolve a msg mais antiga de cada chat 1:1 (@s.whatsapp.net/@lid),
// mais recentes primeiro, até limitChats chats. Ignora grupos e canais.
func (s *sessionStore) oldestPerChat(ctx context.Context, sessionID string, limitChats int) ([]anchorMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT chat_jid, msg_id, ts, from_me FROM (
			SELECT DISTINCT ON (chat_jid) chat_jid, msg_id, ts, from_me
			FROM messages
			WHERE session_id = $1
			  AND chat_jid NOT LIKE '%@g.us'
			  AND chat_jid NOT LIKE '%@newsletter'
			  AND chat_jid NOT LIKE '%@broadcast'
			ORDER BY chat_jid, ts ASC
		) t
		ORDER BY ts DESC LIMIT $2`, sessionID, limitChats)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []anchorMessage{}
	for rows.Next() {
		var a anchorMessage
		if err := rows.Scan(&a.ChatJID, &a.MsgID, &a.TS, &a.FromMe); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// oldestInChat devolve a msg mais antiga de um chat específico (âncora on-demand).
func (s *sessionStore) oldestInChat(ctx context.Context, sessionID, chatJID string) (anchorMessage, error) {
	var a anchorMessage
	err := s.db.QueryRowContext(ctx, `
		SELECT chat_jid, msg_id, ts, from_me FROM messages
		WHERE session_id = $1 AND chat_jid = $2
		ORDER BY ts ASC LIMIT 1`, sessionID, chatJID).Scan(&a.ChatJID, &a.MsgID, &a.TS, &a.FromMe)
	if err == sql.ErrNoRows {
		return a, nil
	}
	return a, err
}

// listChats devolve uma visão geral das conversas (uma linha por chat_jid),
// ordenadas pela última mensagem.
func (s *sessionStore) listChats(ctx context.Context, sessionID string, limit, offset int) ([]chatOverview, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.chat_jid, m.body, m.type, m.ts, m.from_me, c.cnt
		FROM messages m
		JOIN (
			SELECT chat_jid, MAX(ts) AS max_ts, COUNT(*) AS cnt
			FROM messages WHERE session_id = $1 GROUP BY chat_jid
		) c ON c.chat_jid = m.chat_jid AND c.max_ts = m.ts
		WHERE m.session_id = $1
		ORDER BY m.ts DESC LIMIT $2 OFFSET $3`, sessionID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []chatOverview{}
	for rows.Next() {
		var o chatOverview
		var body sql.NullString
		if err := rows.Scan(&o.ChatJID, &body, &o.LastType, &o.LastTS, &o.LastFromMe, &o.Count); err != nil {
			return nil, err
		}
		o.LastBody = body.String
		out = append(out, o)
	}
	return out, rows.Err()
}

// apiSentPayload monta o payload do webhook "message" de um envio pela API, no
// mesmo formato do evento recebido, marcado com source "api".
func (s *Session) apiSentPayload(chat, sender types.JID, msgID string, ts int64, msg *waE2E.Message) map[string]any {
	evt := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: true, IsGroup: chat.Server == types.GroupServer},
			ID:            msgID,
			Timestamp:     time.UnixMilli(ts),
		},
		Message: msg,
	}
	out := s.messagePayload(evt)
	out["source"] = "api"
	return out
}

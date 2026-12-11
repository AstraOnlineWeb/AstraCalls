package main

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Sincronização de CANAIS (newsletters) seguidos com o Chatwoot.
//
// Post de canal só chega como events.Message quando a conta é dona/admin do
// canal. De canal que a conta apenas SEGUE, o WhatsApp não entrega nada por
// evento, e o NewsletterSubscribeLiveUpdates do whatsmeow traz só metadados
// (sem o corpo do post). Por isso, para cada canal aberto no Chatwoot
// (POST .../chatwoot/channels/{id}/open), buscamos periodicamente os posts
// recentes com GetNewsletterMessages (que vem com o corpo) e entregamos os novos
// pelo mesmo caminho dos eventos (chatwootPushChannel), com fila de reentrega.
//
// WACALLS_CHANNEL_SYNC_MINUTES: intervalo da busca (padrão 10; 0 desliga).
// WACALLS_CHANNEL_SYNC_BACKFILL: quantos posts recentes entram na 1ª rodada de
// um canal recém-aberto (padrão 5).

var (
	channelSyncInterval = time.Duration(envInt("WACALLS_CHANNEL_SYNC_MINUTES", 10)) * time.Minute
	channelSyncBackfill = envInt("WACALLS_CHANNEL_SYNC_BACKFILL", 5)
)

// channelSyncFetch é quantos posts recentes pedimos por canal a cada rodada.
const channelSyncFetch = 30

// channelSyncLocks impede duas rodadas simultâneas da mesma sessão (o ticker e o
// gatilho do "open"), que entregariam o mesmo post duas vezes.
var channelSyncLocks sync.Map // session id -> *sync.Mutex

// newChannelPosts devolve, em ordem crescente de server id, os posts posteriores
// a last. Com last == 0 (canal nunca sincronizado), devolve só os backfill mais
// recentes, para não despejar o histórico inteiro do canal no Chatwoot.
func newChannelPosts(msgs []*types.NewsletterMessage, last int64, backfill int) []*types.NewsletterMessage {
	out := make([]*types.NewsletterMessage, 0, len(msgs))
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if int64(m.MessageServerID) > last {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MessageServerID < out[j].MessageServerID })
	if last == 0 {
		if backfill <= 0 {
			return nil
		}
		if len(out) > backfill {
			out = out[len(out)-backfill:]
		}
	}
	return out
}

// channelPostEvent embrulha um post buscado como events.Message, para reaproveitar
// a montagem de conteúdo (texto, mídia, enquete) e a entrega dos eventos.
func channelPostEvent(channel types.JID, m *types.NewsletterMessage) *events.Message {
	id := m.MessageID
	if id == "" {
		id = "nl:" + channel.User + ":" + strconv.FormatInt(int64(m.MessageServerID), 10)
	}
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: channel, Sender: channel},
			ID:            id,
			Timestamp:     m.Timestamp,
		},
		Message: m.Message,
	}
}

// channelRoleDelivers diz se o papel da conta no canal já faz os posts chegarem
// por evento (dono/admin). Nesses, a busca duplicaria a entrega.
func channelRoleDelivers(role types.NewsletterRole) bool {
	return role == types.NewsletterRoleOwner || role == types.NewsletterRoleAdmin
}

// enableChannelSync marca o canal para sincronizar e dispara uma rodada já, para
// os posts recentes aparecerem logo depois de abrir a conversa.
func (s *Session) enableChannelSync(channel types.JID) {
	if channelSyncInterval <= 0 || s.mgr == nil || s.mgr.store == nil {
		return
	}
	if err := s.mgr.store.addChannelSync(s.mgr.appCtx, s.id, channel.String()); err != nil {
		s.log.Warn("canais: registrar sincronização falhou", "err", err, "channel", channel.String())
		return
	}
	go s.syncChannels()
}

func (s *Session) runChannelSync() {
	if channelSyncInterval <= 0 {
		return
	}
	ticker := time.NewTicker(channelSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.mgr.appCtx.Done():
			return
		case <-ticker.C:
			s.syncChannels()
		}
	}
}

// syncChannels roda uma rodada: para cada canal marcado, entrega ao Chatwoot os
// posts novos e avança o marcador. Falha num canal não interrompe os outros.
func (s *Session) syncChannels() {
	if s.mgr == nil || s.mgr.store == nil {
		return
	}
	mu, _ := channelSyncLocks.LoadOrStore(s.id, &sync.Mutex{})
	lock := mu.(*sync.Mutex)
	if !lock.TryLock() {
		return // outra rodada em andamento
	}
	defer lock.Unlock()

	cfg := s.getChatwoot()
	if !cfg.valid() || !cfg.Channels {
		return
	}
	if s.client == nil || !s.client.IsConnected() || !s.client.IsLoggedIn() {
		return
	}
	ctx, cancel := context.WithTimeout(s.mgr.appCtx, 2*time.Minute)
	defer cancel()

	marks, err := s.mgr.store.listChannelSync(ctx, s.id)
	if err != nil || len(marks) == 0 {
		if err != nil {
			s.log.Warn("canais: ler marcadores falhou", "err", err)
		}
		return
	}
	// papel da conta em cada canal seguido (uma consulta só por rodada)
	roles := map[string]types.NewsletterRole{}
	if subs, err := s.client.GetSubscribedNewsletters(ctx); err == nil {
		for _, n := range subs {
			if n != nil && n.ViewerMeta != nil {
				roles[n.ID.String()] = n.ViewerMeta.Role
			}
		}
	}

	for chatID, last := range marks {
		if channelRoleDelivers(roles[chatID]) {
			continue
		}
		channel, err := types.ParseJID(chatID)
		if err != nil {
			continue
		}
		msgs, err := s.client.GetNewsletterMessages(ctx, channel, &whatsmeow.GetNewsletterMessagesParams{Count: channelSyncFetch})
		if err != nil {
			s.log.Debug("canais: buscar posts falhou", "err", err, "channel", chatID)
			continue
		}
		posts := newChannelPosts(msgs, last, channelSyncBackfill)
		if len(posts) == 0 {
			if last == 0 && len(msgs) > 0 {
				// backfill desligado: só fixa o marcador no post mais recente
				_ = s.mgr.store.setChannelSync(ctx, s.id, chatID, maxServerID(msgs))
			}
			continue
		}
		for _, m := range posts {
			if m.Message != nil {
				// chatwootSend enfileira para reentrega se o Chatwoot falhar, então
				// o marcador pode avançar mesmo assim.
				s.chatwootPushChannel(cfg, channelPostEvent(channel, m))
			}
			last = int64(m.MessageServerID)
		}
		if err := s.mgr.store.setChannelSync(ctx, s.id, chatID, last); err != nil {
			s.log.Warn("canais: gravar marcador falhou", "err", err, "channel", chatID)
		}
	}
}

func maxServerID(msgs []*types.NewsletterMessage) int64 {
	var max int64
	for _, m := range msgs {
		if m != nil && int64(m.MessageServerID) > max {
			max = int64(m.MessageServerID)
		}
	}
	return max
}

// ---------- store ----------

// addChannelSync marca o canal para sincronizar. Idempotente: reabrir um canal
// já marcado não volta o marcador.
func (s *sessionStore) addChannelSync(ctx context.Context, sessionID, channelJID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO channel_sync (session_id, channel_jid, last_server_id, updated_at)
		VALUES ($1, $2, 0, $3)
		ON CONFLICT (session_id, channel_jid) DO NOTHING`,
		sessionID, channelJID, nowMillis())
	return err
}

func (s *sessionStore) setChannelSync(ctx context.Context, sessionID, channelJID string, last int64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE channel_sync SET last_server_id = $1, updated_at = $2
		WHERE session_id = $3 AND channel_jid = $4`,
		last, nowMillis(), sessionID, channelJID)
	return err
}

func (s *sessionStore) listChannelSync(ctx context.Context, sessionID string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT channel_jid, last_server_id FROM channel_sync WHERE session_id = $1`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var jid string
		var last int64
		if err := rows.Scan(&jid, &last); err != nil {
			return nil, err
		}
		out[jid] = last
	}
	return out, rows.Err()
}

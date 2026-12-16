package main

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// Saúde da sessão: avisos que aparecem no painel (SessionInfo.Warnings) e vão
// para o webhook "session_warning".
//
//   - devices_limit: o WhatsApp só toca LIGAÇÃO RECEBIDA no celular quando a
//     conta tem mais de 4 aparelhos conectados (FAQ do WhatsApp). Com 4 já
//     avisamos que está no limite.
//   - age_checkpoint: conexão recusada com 416 u13_checkpoint (o WhatsApp pede
//     confirmação de idade no celular). A sessão NÃO é apagada; tentamos de novo
//     de tempos em tempos até o dono confirmar.
//   - zombie: a conexão parece de pé mas nada chega há muito tempo; o vigia
//     reconecta (ver zombieWatch).

// SessionWarning é um aviso exibido no card da sessão.
type SessionWarning struct {
	Code   string `json:"code"`
	Level  string `json:"level"` // info | warn | error
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

const (
	maxCallDevices        = 4 // acima disso, ligação recebida só toca no celular
	devicesRefreshEvery   = time.Hour
	ageRetryEvery         = 10 * time.Minute
	ageCheckpointReason   = 416
	defaultZombieSilence  = 60 * time.Minute
	zombieMinReconnectGap = 60 * time.Minute
)

// sessionHealth guarda o estado dos avisos (protegido por mu próprio para não
// disputar o s.mu do resto da sessão).
type sessionHealth struct {
	mu               sync.Mutex
	linkedDevices    int // aparelhos conectados além do celular (inclui o AstraCalls); -1 = desconhecido
	devicesCheckedAt time.Time
	ageCheckpoint    bool
	ageSince         time.Time
	lastInbound      time.Time
	zombieReconnects int
	lastZombieFix    time.Time
	loopsStarted     bool
}

func (s *Session) healthState() *sessionHealth {
	s.healthOnce.Do(func() { s.health = &sessionHealth{linkedDevices: -1} })
	return s.health
}

// warnings monta a lista de avisos atuais.
func (s *Session) warnings() []SessionWarning {
	h := s.healthState()
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []SessionWarning
	if h.ageCheckpoint {
		out = append(out, SessionWarning{
			Code: "age_checkpoint", Level: "error",
			Title:  "WhatsApp pede confirmação de idade",
			Detail: "O WhatsApp bloqueou a conexão até o dono da conta confirmar a idade. Abra o WhatsApp no celular, siga o aviso de confirmação e aguarde: o AstraCalls reconecta sozinho em até 10 minutos.",
		})
	}
	switch n := h.linkedDevices; {
	case n > maxCallDevices:
		out = append(out, SessionWarning{
			Code: "devices_limit", Level: "error",
			Title: fmt.Sprintf("%d aparelhos conectados: ligações recebidas não chegam aqui", n),
			Detail: fmt.Sprintf("Com mais de %d aparelhos conectados, o WhatsApp só toca as ligações recebidas no celular. "+
				"No celular, vá em Aparelhos conectados e desconecte os que não usa (WhatsApp Web, Desktop, outras APIs) até ficar com %d ou menos.", maxCallDevices, maxCallDevices),
		})
	case n == maxCallDevices:
		out = append(out, SessionWarning{
			Code: "devices_limit", Level: "warn",
			Title:  fmt.Sprintf("%d aparelhos conectados: no limite", n),
			Detail: fmt.Sprintf("Se mais um aparelho for conectado, as ligações recebidas deixam de chegar no AstraCalls (o WhatsApp só toca no celular acima de %d).", maxCallDevices),
		})
	}
	return out
}

// linkedDeviceCount devolve o último número de aparelhos lido (-1 = desconhecido).
func (s *Session) linkedDeviceCount() int {
	h := s.healthState()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.linkedDevices
}

// countCompanions conta os aparelhos conectados (device != 0) de uma lista.
func countCompanions(devs []types.JID) int {
	seen := map[uint16]bool{}
	for _, d := range devs {
		if d.Device != 0 {
			seen[d.Device] = true
		}
	}
	return len(seen)
}

// refreshLinkedDevices consulta os aparelhos da própria conta e atualiza o aviso.
func (s *Session) refreshLinkedDevices(ctx context.Context) {
	if s.client == nil || s.client.Store.ID == nil {
		return
	}
	own := s.client.Store.ID.ToNonAD()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	devs, err := s.client.GetUserDevices(cctx, []types.JID{own})
	cancel()
	if err != nil {
		s.log.Debug("contagem de aparelhos falhou", "err", err)
		return
	}
	n := countCompanions(devs)
	h := s.healthState()
	h.mu.Lock()
	prev := h.linkedDevices
	h.linkedDevices = n
	h.devicesCheckedAt = time.Now()
	h.mu.Unlock()
	if prev != n {
		s.log.Info("aparelhos conectados na conta", "count", n)
		s.mgr.broker.emitSessionList(s.mgr.infos())
		if n >= maxCallDevices {
			s.dispatchWebhook("session_warning", map[string]any{"code": "devices_limit", "linkedDevices": n,
				"callsReachApi": n <= maxCallDevices})
		}
	}
}

// startHealthLoops sobe (uma vez por sessão) a recontagem de aparelhos e o vigia
// de sessão zumbi.
func (s *Session) startHealthLoops(ctx context.Context) {
	h := s.healthState()
	h.mu.Lock()
	if h.loopsStarted {
		h.mu.Unlock()
		return
	}
	h.loopsStarted = true
	h.mu.Unlock()
	go func() {
		t := time.NewTicker(devicesRefreshEvery)
		defer t.Stop()
		for {
			select {
			case <-s.mgr.appCtx.Done():
				return
			case <-t.C:
				if s.client != nil && s.client.IsConnected() {
					s.refreshLinkedDevices(s.mgr.appCtx)
				}
			}
		}
	}()
	go s.zombieWatch()
}

// onConnectedHealth: chamado no events.Connected.
func (s *Session) onConnectedHealth() {
	h := s.healthState()
	h.mu.Lock()
	wasAge := h.ageCheckpoint
	h.ageCheckpoint = false
	h.lastInbound = time.Now()
	h.mu.Unlock()
	if wasAge {
		s.log.Info("confirmação de idade resolvida; conectado de novo")
		s.mgr.broker.emitSessionList(s.mgr.infos())
	}
	go func() {
		time.Sleep(20 * time.Second)
		s.refreshLinkedDevices(s.mgr.appCtx)
	}()
	s.startHealthLoops(s.mgr.appCtx)
}

// markInbound registra que algo chegou do servidor (vigia de zumbi).
func (s *Session) markInbound() {
	h := s.healthState()
	h.mu.Lock()
	h.lastInbound = time.Now()
	h.mu.Unlock()
}

// handleConnectFailure trata as recusas de conexão que o whatsmeow não traduz.
func (s *Session) handleConnectFailure(evt *events.ConnectFailure) {
	violation := ""
	if evt.Raw != nil {
		violation = evt.Raw.AttrGetter().OptionalString("violation_reason")
	}
	s.log.Warn("conexão recusada pelo WhatsApp", "reason", int(evt.Reason), "violation", violation, "message", evt.Message)
	if int(evt.Reason) != ageCheckpointReason && violation != "u13_checkpoint" {
		s.dispatchWebhook("session_warning", map[string]any{"code": "connect_failure",
			"reason": int(evt.Reason), "violation": violation, "message": evt.Message})
		return
	}
	h := s.healthState()
	h.mu.Lock()
	already := h.ageCheckpoint
	h.ageCheckpoint = true
	if !already {
		h.ageSince = time.Now()
	}
	h.mu.Unlock()
	s.mgr.broker.emitSessionList(s.mgr.infos())
	if already {
		return
	}
	s.dispatchWebhook("session_warning", map[string]any{"code": "age_checkpoint",
		"reason": int(evt.Reason), "violation": violation})
	go s.notifyDisconnected("bloqueada até o dono confirmar a idade no WhatsApp",
		"Abra o WhatsApp no celular e confirme a idade. O AstraCalls reconecta sozinho depois.")
	go s.retryAfterAgeCheckpoint()
}

// retryAfterAgeCheckpoint tenta reconectar a cada 10 min enquanto o bloqueio de
// idade durar (o whatsmeow não reconecta sozinho em recusa desconhecida).
func (s *Session) retryAfterAgeCheckpoint() {
	t := time.NewTicker(ageRetryEvery)
	defer t.Stop()
	for {
		select {
		case <-s.mgr.appCtx.Done():
			return
		case <-t.C:
		}
		h := s.healthState()
		h.mu.Lock()
		still := h.ageCheckpoint
		h.mu.Unlock()
		if !still || s.client == nil || s.client.Store.ID == nil {
			return
		}
		if s.client.IsConnected() {
			continue
		}
		if err := s.client.Connect(); err != nil {
			s.log.Debug("nova tentativa após bloqueio de idade falhou", "err", err)
		}
	}
}

// zombieSilence lê WACALLS_ZOMBIE_SILENCE_MIN (0/off desliga o vigia).
func zombieSilence() time.Duration {
	v := envStr("WACALLS_ZOMBIE_SILENCE_MIN", "")
	if v == "" {
		return defaultZombieSilence
	}
	if v == "off" || v == "0" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 5 {
		return time.Duration(n) * time.Minute
	}
	return defaultZombieSilence
}

// zombieDecision diz se o vigia deve reconectar agora.
func zombieDecision(now, lastInbound, lastFix time.Time, silence time.Duration, connected, inCall bool) bool {
	if silence <= 0 || !connected || inCall || lastInbound.IsZero() {
		return false
	}
	if now.Sub(lastInbound) < silence {
		return false
	}
	return lastFix.IsZero() || now.Sub(lastFix) >= zombieMinReconnectGap
}

// zombieWatch: se nada chega do servidor por muito tempo com a conexão "de pé",
// reconecta (o WhatsApp entrega o que ficou pendente ao reconectar). Nunca
// durante ligação; no máximo 1 vez por hora.
func (s *Session) zombieWatch() {
	silence := zombieSilence()
	if silence <= 0 {
		return
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-s.mgr.appCtx.Done():
			return
		case <-t.C:
		}
		if s.client == nil || s.client.Store.ID == nil {
			continue
		}
		h := s.healthState()
		h.mu.Lock()
		last, fix := h.lastInbound, h.lastZombieFix
		h.mu.Unlock()
		inCall := s.reg != nil && s.reg.count() > 0
		if !zombieDecision(time.Now(), last, fix, silence, s.client.IsConnected(), inCall) {
			continue
		}
		silentFor := time.Since(last).Round(time.Minute)
		s.log.Warn("sessão sem receber nada; reconectando (vigia de sessão zumbi)", "silentFor", silentFor.String())
		h.mu.Lock()
		h.lastZombieFix = time.Now()
		h.zombieReconnects++
		n := h.zombieReconnects
		h.lastInbound = time.Now() // dá uma janela inteira até a próxima avaliação
		h.mu.Unlock()
		s.client.Disconnect()
		if err := s.client.Connect(); err != nil {
			s.log.Warn("reconexão do vigia falhou", "err", err)
		}
		s.dispatchWebhook("session_health", map[string]any{"state": "reconnected", "reason": "no_inbound",
			"silentFor": silentFor.String(), "reconnects": n})
	}
}

// ---- chats restritos / mensagem indisponível ----

var unavailableSeen sync.Map // sessão|id -> time

// handleUnavailableOther trata o placeholder <unavailable> que não é
// visualização única: chats restritos ("só no celular") e outros casos em que o
// WhatsApp avisa que chegou mensagem mas não entrega o conteúdo ao aparelho
// conectado. Sem isto a mensagem sumia calada; agora vira nota no Chatwoot e
// evento no webhook.
func (s *Session) handleUnavailableOther(evt *events.UndecryptableMessage) {
	key := s.id + "|" + string(evt.Info.ID)
	if _, dup := unavailableSeen.LoadOrStore(key, time.Now()); dup {
		return
	}
	go func() { time.Sleep(time.Hour); unavailableSeen.Delete(key) }()
	s.dispatchWebhook("message_unavailable", map[string]any{
		"id":          evt.Info.ID,
		"chat":        evt.Info.Chat.String(),
		"sender":      evt.Info.Sender.String(),
		"senderPhone": s.realPhone(evt.Info.Sender),
		"pushName":    evt.Info.PushName,
		"timestamp":   evt.Info.Timestamp.UnixMilli(),
		"type":        string(evt.UnavailableType),
		"fromMe":      evt.Info.IsFromMe,
		"restricted":  evt.UnavailableType == events.UnavailableTypeSenderDrop,
	})
	if evt.Info.IsFromMe {
		return
	}
	if evt.UnavailableType != events.UnavailableTypeSenderDrop {
		// O whatsmeow pede a mensagem ao celular da conta (AutomaticMessageRerequestFromPhone).
		// Se ela não voltar no prazo, avisa no Chatwoot para não sumir em silêncio.
		if phoneResendEnabled && phoneResendWait > 0 {
			s.awaitPhoneResend(evt)
		}
		return
	}
	cfg := s.getChatwoot()
	if !cfg.valid() {
		return
	}
	convID, prefix, ok := s.viewOnceConversation(cfg, &evt.Info)
	if !ok {
		return
	}
	notice := prefix + "📵 _Mensagem disponível só no celular_\n_O cliente enviou uma mensagem, mas o WhatsApp não entregou o conteúdo aos aparelhos conectados (conversa restrita ou conteúdo bloqueado para a API). Veja no celular da empresa._"
	if err := cfg.postText(convID, notice, cwIncoming, "", "", 0, nil); err != nil {
		s.log.Error("chatwoot: aviso de mensagem indisponível falhou", "err", err)
	}
}

// phoneResendEnabled liga o pedido ao celular das mensagens <unavailable/>.
var phoneResendEnabled = envInt("WACALLS_PHONE_RESEND", 1) != 0

// phoneResendWait é quanto esperar o celular devolver a mensagem antes do aviso
// no Chatwoot. 0 desliga o aviso (o pedido ao celular continua).
var phoneResendWait = time.Duration(envInt("WACALLS_PHONE_RESEND_WAIT_SECONDS", 90)) * time.Second

// unavailablePending: sessão|id -> chan fechado quando a mensagem é recuperada.
var unavailablePending sync.Map

// markUnavailableRecovered é chamado em todo events.Message: se o ID estava
// aguardando, encerra a espera (sem aviso). A cópia pode vir do celular da conta
// (UnavailableRequestID preenchido) ou do próprio remetente, que reenvia sozinho.
func (s *Session) markUnavailableRecovered(evt *events.Message) {
	if !hasDeliverableContent(evt) {
		return // só a chave do grupo: o conteúdo ainda não chegou
	}
	key := s.id + "|" + string(evt.Info.ID)
	if v, ok := unavailablePending.LoadAndDelete(key); ok {
		close(v.(chan struct{}))
		if evt.UnavailableRequestID != "" {
			s.log.Info("mensagem indisponível recuperada pelo celular", "id", evt.Info.ID,
				"chat", evt.Info.Chat.String(), "requestId", evt.UnavailableRequestID)
		} else {
			s.log.Info("mensagem indisponível reenviada pelo remetente", "id", evt.Info.ID,
				"chat", evt.Info.Chat.String())
		}
	}
}

func (s *Session) awaitPhoneResend(evt *events.UndecryptableMessage) {
	key := s.id + "|" + string(evt.Info.ID)
	done := make(chan struct{})
	if _, dup := unavailablePending.LoadOrStore(key, done); dup {
		return
	}
	if deliveredMessages.has(key) {
		unavailablePending.Delete(key) // chegou antes de a espera ser registrada
		return
	}
	go func() {
		select {
		case <-done:
			return
		case <-time.After(phoneResendWait):
		}
		if _, still := unavailablePending.LoadAndDelete(key); !still {
			return // recuperada no limite do prazo
		}
		s.log.Warn("mensagem indisponível não devolvida pelo celular", "id", evt.Info.ID,
			"chat", evt.Info.Chat.String(), "type", string(evt.UnavailableType), "wait", phoneResendWait.String())
		s.dispatchWebhook("message_unavailable_timeout", map[string]any{
			"id": evt.Info.ID, "chat": evt.Info.Chat.String(), "sender": evt.Info.Sender.String(),
			"senderPhone": s.realPhone(evt.Info.Sender), "type": string(evt.UnavailableType),
			"timestamp": evt.Info.Timestamp.UnixMilli(),
		})
		cfg := s.getChatwoot()
		if !cfg.valid() {
			return
		}
		convID, prefix, ok := s.viewOnceConversation(cfg, &evt.Info)
		if !ok {
			return
		}
		what := "uma mensagem"
		if evt.Info.Type == "media" {
			what = "uma mídia (foto, vídeo, áudio ou arquivo)"
		}
		notice := prefix + "⏳ _Mensagem não recebida pela conexão_\n_O cliente enviou " + what +
			" às " + evt.Info.Timestamp.In(brt).Format("15:04") +
			", mas o WhatsApp não entregou o conteúdo a este aparelho e o celular da empresa não o reenviou. Veja no celular._"
		if err := cfg.postText(convID, notice, cwIncoming, "", "", 0, nil); err != nil {
			s.log.Error("chatwoot: aviso de mensagem não recebida falhou", "err", err)
		}
	}()
}

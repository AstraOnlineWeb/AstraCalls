package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"wacalls/internal/voip/call"
	"wacalls/internal/voip/core"
	"wacalls/internal/voip/media"
	"wacalls/internal/voip/signaling"
	"wacalls/internal/voip/wanode"
	"wacalls/internal/wa"

	"database/sql"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type Session struct {
	id   string
	name string
	mgr  *SessionManager
	log  *slog.Logger

	client *whatsmeow.Client
	reg    *callRegistry

	// cache número(PN)->JID canônico do WhatsApp (via IsOnWhatsApp). Corrige o 9º
	// dígito brasileiro: o WhatsApp registra o número numa forma canônica (às vezes
	// sem o 9) e o whatsmeow novo recusa enviar a um PN cujo LID não resolve
	// ("no LID found"). thread-safe (sync.Map), sem init.
	canonCache sync.Map

	// store próprio desta sessão (1 banco por sessão)
	waContainer *sqlstore.Container
	waDB        *sql.DB

	// avisos de saúde da sessão (aparelhos, idade, zumbi) — ver sessionhealth.go
	health     *sessionHealth
	healthOnce sync.Once

	mu        sync.Mutex
	auth      AuthSnapshot
	webhooks  []WebhookTarget // webhooks da sessão (o "default" é o da rota antiga /webhook)
	webhookMu sync.Mutex      // serializa alterar+persistir a lista de webhooks
	avatars   avatarCache     // foto de perfil p/ o Chatwoot (ver avatarcache.go)
	// nome dos grupos p/ os fluxos automáticos (ver cachedGroupName)
	groupNames avatarCache
	// última rebusca de grupo após envio recusado (ver allowGroupRefresh)
	groupRefreshed sync.Map
	chatwoot       ChatwootConfig
	recording      bool           // grava as chamadas desta sessão (opt-in)
	proxy          string         // proxy de saída da conexão WhatsApp (http/https/socks5)
	options        sessionOptions // ler automático / sempre online (ver sessionoptions.go)
	// offlineTimer volta a conta para "offline" após o pulso de presença.
	offlineTimer *time.Timer
	lastJID      string // último número (JID) que esteve conectado; mantido após desconectar

	// Credenciais SIP desta sessão (modelo Wavoip: o PBX do cliente se registra
	// no AstraCalls usando estes dados). Definidas na criação da sessão.
	SIPUser string
	SIPPass string
	SIPURL  string

	// Modelo 2 (UAC): esta sessão se REGISTRA num PBX externo. Protegido por s.mu.
	SIPExtEnabled bool
	SIPExtHost    string
	SIPExtPort    int
	SIPExtUser    string
	SIPExtPass    string
	SIPExtDest    string
	SIPExtProxy   string // outbound proxy (host[:porta]) — p/ onde mandar REGISTER/INVITE; vazio = usa Host
	// SIPAgent: o que fazer com INVITE entrante (originar WhatsApp ou atender p/ o agente).
	SIPAgent sipAgentOpts
	// estado do registro no PBX externo (registering/registered/failed), atualizado
	// pelo registrador UAC; exibido no painel. Protegido por s.mu.
	sipExtStatus string
	sipExtError  string

	// downAlerted evita repetir o aviso de "sessão desconectada" no Chatwoot
	// enquanto ela segue caída; volta a false ao reconectar (events.Connected).
	downAlerted bool

	// Estado da última restrição/time-lock (shadow-ban 463) que o WhatsApp empurra
	// via NotifyAccountReachoutTimelock. O protocolo não tem consulta — só push —,
	// então guardamos o último estado em cache. Protegido por s.mu.
	restrictionActive    bool
	restrictionType      string
	restrictionEndsAt    time.Time
	restrictionUpdatedAt time.Time
	restrictionAlerted   bool // evita repetir o alerta no Chatwoot enquanto ativa

	// Limite de conversas novas (message capping, ver capping.go). Protegido por s.mu.
	capping        *messageCapping
	cappingAt      time.Time
	cappingErr     string
	cappingAlerted string // último status alertado no Chatwoot ("" = nenhum)

	// sentIDs guarda os IDs de mensagens que ESTE cliente enviou, com a origem
	// (API ou agente do Chatwoot), para decidir o que fazer quando voltarem como
	// evento from_me. msgID -> selfSent.
	sentIDs sync.Map

	// importedMsgIDs deduplica a importação de histórico entre os chunks do
	// HistorySync (e reconexões enquanto o processo vive). msgID -> struct{}.
	importedMsgIDs sync.Map
	// importMu serializa a importação de histórico: os chunks do HistorySync
	// chegam em goroutines separadas e criariam contatos/conversas duplicados no
	// Chatwoot se rodassem ensureContact/ensureConversation concorrentemente.
	importMu sync.Mutex

	// Chamada em GRUPO (experimental, atrás da flag WACALLS_GROUP_CALLS). Criado sob
	// demanda. Protegido por s.mu.
	groupCall *call.GroupCallManager
	// Roster da chamada de grupo ativa: número do LID (parte antes do ':') -> telefone
	// e nome, p/ o painel rotular os vídeos com número+nome em vez do @lid.
	groupRoster map[string]groupRosterEntry
}

// Origem de uma mensagem enviada por nós. O agente do Chatwoot nunca é espelhado
// (a mensagem já está na conversa); a API é espelhada quando o toggle mirror_api
// da sessão está ligado.
const (
	selfSentAPI      = "api"
	selfSentChatwoot = "chatwoot"
)

type selfSent struct {
	origin string
	ts     int64
}

// markSelfSent registra uma mensagem enviada por nós (com prune do que é antigo).
func (s *Session) markSelfSent(id, origin string) {
	if id == "" {
		return
	}
	now := time.Now().UnixMilli()
	s.sentIDs.Store(id, selfSent{origin: origin, ts: now})
	s.sentIDs.Range(func(k, v any) bool {
		if e, ok := v.(selfSent); ok && now-e.ts > 10*60*1000 {
			s.sentIDs.Delete(k)
		}
		return true
	})
}

// selfSentOrigin diz se a mensagem foi enviada por nós e por qual caminho
// (selfSentAPI/selfSentChatwoot). ok=false => veio do aparelho.
func (s *Session) selfSentOrigin(id string) (origin string, ok bool) {
	v, found := s.sentIDs.Load(id)
	if !found {
		return "", false
	}
	e, cast := v.(selfSent)
	if !cast {
		return "", false
	}
	return e.origin, true
}

// sendAndMark envia uma mensagem, a registra como "enviada por nós" e devolve o
// ID da mensagem do WhatsApp (usado p/ gravar o source_id no Chatwoot).
// sendResolvingLID envia a mensagem e, no ErrRecipientNotOnWhatsApp (número sem
// mapeamento PN↔LID no store — ex.: 9º dígito BR), resolve o LID+PN canônicos via
// IsOnWhatsApp, GRAVA o mapeamento e reenvia PELO PN (e por fim pelo @lid cru).
// Usado por TODOS os envios (sendTo/API e sendAndMark/Chatwoot) para que o 9º
// dígito não quebre nenhum caminho de envio.
//
// Em grupo, liga CheckPermissions: se o grupo só aceita mensagens de admins e a
// conta não é admin, o whatsmeow recusa na hora (ErrNoPermissionInGroup) em vez
// de mandar uma mensagem que o WhatsApp descarta.
func (s *Session) sendResolvingLID(ctx context.Context, jid types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if jid.Server == types.GroupServer {
		if len(extra) == 0 {
			extra = []whatsmeow.SendRequestExtra{{}}
		}
		extra[0].CheckPermissions = true
	}
	jid = s.canonicalBRTarget(ctx, jid)
	resp, err := s.client.SendMessage(ctx, jid, msg, extra...)
	if errors.Is(err, whatsmeow.ErrNoPermissionInGroup) {
		// o cache de grupo do whatsmeow só é atualizado por notificações; se o
		// grupo mudou com a sessão offline (deixou de ser só de admins, conta
		// promovida) ele está velho. Rebusca as informações (atualiza o cache)
		// e tenta uma vez antes de recusar (no máximo 1 rebusca por grupo a
		// cada 5 min).
		if s.allowGroupRefresh(jid, time.Now()) {
			if _, gerr := s.client.GetGroupInfo(ctx, jid); gerr == nil {
				resp, err = s.client.SendMessage(ctx, jid, msg, extra...)
			}
		}
	}
	if jid.Server == types.GroupServer && isStaleGroupAddressing(err) {
		// 421 = STALE_GROUP_ADDRESSING_MODE: o grupo mudou de modo (telefone ↔
		// LID) e o cache local está velho. Rebusca (atualiza modo e
		// participantes) e tenta uma vez.
		if s.allowGroupRefresh(jid, time.Now()) {
			if _, gerr := s.client.GetGroupInfo(ctx, jid); gerr == nil {
				s.log.Info("reenvio ao grupo após 421 (modo de endereçamento desatualizado)", "group", jid.String())
				resp, err = s.client.SendMessage(ctx, jid, msg, extra...)
			}
		}
	}
	if err != nil && isLIDResolveErr(err) && jid.Server == types.DefaultUserServer {
		if lid, pn, ok := s.resolveCanonical(ctx, jid); ok {
			s.client.StoreLIDPNMapping(ctx, lid, pn)
			s.log.Info("reenvio após gravar mapeamento LID", "orig", jid.String(), "lid", lid.String(), "pn", pn.String())
			resp, err = s.client.SendMessage(ctx, pn, msg, extra...)
			if err != nil {
				s.log.Warn("envio pelo PN falhou; tentando @lid direto", "err", err, "lid", lid.String())
				resp, err = s.client.SendMessage(ctx, lid, msg, extra...)
			}
		}
	}
	return resp, err
}

// isStaleGroupAddressing reconhece o ack de erro 421 do servidor no envio a
// grupo (modo de endereçamento PN/LID desatualizado).
func isStaleGroupAddressing(err error) bool {
	return err != nil && errors.Is(err, whatsmeow.ErrServerReturnedError) &&
		strings.HasSuffix(err.Error(), " 421")
}

func (s *Session) sendAndMark(ctx context.Context, jid types.JID, msg *waE2E.Message) (string, error) {
	resp, err := s.sendResolvingLID(ctx, jid, msg)
	if err != nil {
		return "", err
	}
	s.markSelfSent(resp.ID, selfSentChatwoot)
	return resp.ID, nil
}

// canonicalBRTarget corrige o destino de número brasileiro antes do envio. O
// whatsmeow troca o PN pelo LID do banco local SEM consultar o WhatsApp; se esse
// mapeamento estiver velho (visto em 14/10/2026: 5561996878959 → LID de outra
// conta), a mensagem sai sem nenhum aparelho do destinatário e a API ainda
// responde sucesso. Aqui o número é conferido no WhatsApp (IsOnWhatsApp, em cache
// por sessão): usa a forma canônica do número (9º dígito) e, se o LID local
// divergir do real, manda direto para o LID real.
func (s *Session) canonicalBRTarget(ctx context.Context, jid types.JID) types.JID {
	u := jid.User
	if jid.Server != types.DefaultUserServer || !strings.HasPrefix(u, "55") || (len(u) != 12 && len(u) != 13) {
		return jid
	}
	lid, pn, ok := s.resolveCanonical(ctx, jid)
	if !ok {
		return jid
	}
	if stored, err := s.client.Store.LIDs.GetLIDForPN(ctx, jid.ToNonAD()); err == nil && !stored.IsEmpty() && stored.User != lid.User {
		s.log.Warn("mapeamento LID local divergente do WhatsApp; enviando ao LID real",
			"pn", jid.String(), "lid_local", stored.String(), "lid_real", lid.String())
		return lid
	}
	if pn.User != "" && pn.User != u {
		return pn
	}
	return jid
}

// isPermanentSendErr indica erro de envio que repetir não resolve: número sem
// WhatsApp ou grupo em que só administradores podem enviar.
func isPermanentSendErr(err error) bool {
	return errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp) || errors.Is(err, whatsmeow.ErrNoPermissionInGroup)
}

// isLIDResolveErr indica que o whatsmeow não conseguiu resolver o LID do
// destinatário (novo requisito do WhatsApp) — normalmente por o número (PN)
// estar num formato que o servidor não reconhece. O "sem LID no servidor" vem
// tipado (ErrRecipientNotOnWhatsApp); a falha de leitura do store local, não.
func isLIDResolveErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp) || strings.Contains(err.Error(), "get LID for PN")
}

type canonInfo struct {
	lid types.JID
	pn  types.JID
	ok  bool
}

// resolveCanonical consulta IsOnWhatsApp e devolve o LID e o PN canônicos do
// número (corrige o 9º dígito brasileiro — o WhatsApp devolve a forma real
// registrada + o LID). Cacheia por sessão. ok=false se o número não é registrado
// ou não tem LID. O pn devolvido é sempre um @s.whatsapp.net (o canônico, ou o
// original como fallback) para casar com StoreLIDPNMapping/GetLIDForPN.
func (s *Session) resolveCanonical(ctx context.Context, jid types.JID) (types.JID, types.JID, bool) {
	if jid.User == "" {
		return types.JID{}, types.JID{}, false
	}
	if v, ok := s.canonCache.Load(jid.User); ok {
		ci := v.(canonInfo)
		return ci.lid, ci.pn, ci.ok
	}
	resp, err := s.client.IsOnWhatsApp(ctx, []string{"+" + jid.User})
	if err != nil || len(resp) == 0 || !resp[0].IsIn {
		s.canonCache.Store(jid.User, canonInfo{ok: false})
		return types.JID{}, types.JID{}, false
	}
	it := resp[0]
	lid := it.JID.ToNonAD()
	pn := it.PhoneNumber.ToNonAD()
	if pn.IsEmpty() || pn.Server != types.DefaultUserServer {
		pn = jid.ToNonAD() // fallback: PN original
	}
	// só é útil quando temos um LID de verdade (@lid) pra gravar/mapear
	if lid.IsEmpty() || lid.Server != types.HiddenUserServer {
		s.canonCache.Store(jid.User, canonInfo{ok: false})
		return types.JID{}, types.JID{}, false
	}
	ci := canonInfo{lid: lid, pn: pn, ok: true}
	s.canonCache.Store(jid.User, ci)
	return lid, pn, true
}

func (s *Session) setChatwoot(c ChatwootConfig) {
	s.mu.Lock()
	s.chatwoot = c
	s.mu.Unlock()
}

func (s *Session) getChatwoot() ChatwootConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatwoot
}

func (s *Session) setRecording(on bool) {
	s.mu.Lock()
	s.recording = on
	s.mu.Unlock()
}

func (s *Session) getRecording() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recording
}

func (s *Session) setProxy(url string) {
	s.mu.Lock()
	s.proxy = url
	s.mu.Unlock()
}

func (s *Session) getProxy() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proxy
}

// applyProxy aplica o proxy configurado ao client whatsmeow. Precisa rodar ANTES
// do Connect(); trocar depois exige reconnect() (o whatsmeow só relê no dial).
func (s *Session) applyProxy() {
	addr := s.getProxy()
	if err := s.client.SetProxyAddress(addr); err != nil {
		s.log.Warn("proxy inválido, conectando sem proxy", "err", err)
	}
}

// reconnect derruba e reconecta a sessão pareada para o novo proxy valer.
func (s *Session) reconnect() {
	if s.client.Store.ID == nil {
		return // não pareada: o proxy será aplicado no próximo pareamento
	}
	s.client.Disconnect()
	s.applyProxy()
	if err := s.client.Connect(); err != nil {
		s.log.Error("reconexão após troca de proxy falhou", "err", err)
	}
}

func newSession(mgr *SessionManager, id, name string, client *whatsmeow.Client) *Session {
	s := &Session{
		id:     id,
		name:   name,
		mgr:    mgr,
		log:    mgr.log.With("session", id),
		client: client,
		auth:   AuthSnapshot{State: "connecting"},
		reg:    newCallRegistry(),
	}
	configureClient(client)
	client.AddEventHandler(s.handleEvent)
	go s.runPresenceKeepalive()
	go s.runCappingRefresh()
	go s.runChannelSync()
	return s
}

// keepPresenceActive marca a conta como disponível para o WhatsApp registrar
// atividade do dispositivo vinculado e não removê-lo por inatividade. Ignora
// silenciosamente ErrNoPushName (o pushname ainda não chegou; reenviamos no
// evento PushNameSetting) e só loga outras falhas em debug.
func (s *Session) keepPresenceActive(ctx context.Context) {
	// Sem pushname o WhatsApp recusa a presença (ErrNoPushName) e o dispositivo
	// nunca é marcado como ativo. No Connected há uma corrida: o pushname pode
	// ainda não ter sido carregado do store/app-state. Esperamos alguns segundos
	// pelo nome real antes de recorrer a um fallback (evita broadcastar o nome
	// genérico quando o real está a caminho). Se mesmo assim não vier, usamos o
	// fallback só para habilitar a presença — o nome real é reenviado no próximo
	// ciclo (PushNameSetting ou keepalive).
	for i := 0; i < 5 && len(s.client.Store.PushName) == 0; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	if len(s.client.Store.PushName) == 0 {
		s.client.Store.PushName = presenceFallbackName
	}
	err := s.client.SendPresence(ctx, types.PresenceAvailable)
	if err != nil {
		if errors.Is(err, whatsmeow.ErrNoPushName) {
			s.log.Warn("keepalive presence: sem pushname, presença não enviada")
		} else {
			s.log.Warn("keepalive presence falhou", "err", err)
		}
		return
	}
	s.log.Info("keepalive presence enviada", "pushname", s.client.Store.PushName)
	// Fica online só o suficiente para registrar atividade: com o dispositivo
	// online o WhatsApp não notifica o celular (ver sessionoptions.go).
	if !s.alwaysOnlineEnabled() {
		s.scheduleOffline()
	}
}

// presenceFallbackName é o pushname usado apenas quando o aparelho não propaga o
// nome real para este dispositivo — necessário para o WhatsApp aceitar a presença
// e manter o companion ativo. É sobrescrito pelo nome real no PushNameSetting.
const presenceFallbackName = "WhatsApp"

// presenceKeepaliveInterval reforça a presença periodicamente: uma conexão
// estável pode ficar dias no ar sem reconectar, e a "última sessão ativa" só é
// atualizada quando enviamos presença — sem esse reforço a data envelhece e o
// WhatsApp acaba agendando a remoção do dispositivo por inatividade.
const presenceKeepaliveInterval = 6 * time.Hour

// runPresenceKeepalive vive junto com a sessão (encerra no shutdown do app) e
// reenvia a presença available enquanto a conta estiver conectada e pareada.
func (s *Session) runPresenceKeepalive() {
	ticker := time.NewTicker(presenceKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.mgr.appCtx.Done():
			return
		case <-ticker.C:
			if s.client.IsConnected() && s.client.IsLoggedIn() {
				s.keepPresenceActive(s.mgr.appCtx)
			}
		}
	}
}

// createCall monta a chamada. record liga a gravação nesta chamada específica —
// o chamador combina o opt-in por sessão (getRecording) com o flag por chamada.
func (s *Session) createCall(callID string, record bool) *call.CallManager {
	cm := call.NewCallManager(wa.NewSocket(s.client), s.log)
	s.wireCall(cm, callID)
	ac := &activeCall{cm: cm, spies: newSpyHub()}
	ac.spies.OnChange = func(n int) { s.mgr.broker.emitCallSpy(s.id, callID, n) }
	if record {
		ac.recorder = newCallRecorder(callID, s.log, time.Now())
		if cw := s.getChatwoot(); recordVideoFor(cw.RecordVideo) {
			ac.recorder.enableVideo(cw.RecordVideoFormat)
		}
	}
	s.reg.add(callID, ac)
	return cm
}

func (s *Session) wireCall(cm *call.CallManager, callID string) {
	cm.OnIncoming = func(c *call.CallInfo) {
		// numa chamada o PeerJid quase sempre vem como LID (123@lid); resolve pro
		// telefone real (PN) e, se der, pro nome do contato — senão a UI/widget
		// mostra o LID cru (issue #9).
		phone, name := s.resolvePeer(c.PeerJid)
		// se o LID não resolveu pelo mapa local, usa o caller_pn que o offer trouxe.
		if phone == "" && c.CallerPn != "" {
			phone = digitsOnly(c.CallerPn)
		}
		// peer EXPOSTO = PN (resolvido ou do offer) ou vazio, NUNCA o LID cru (senão o
		// widget/integração faz `phone || peer` e cria contato lixo — bug 01/10).
		peerOut := phone
		s.mgr.broker.upsertCall(CallRecord{
			SessionID: s.id, CallID: c.CallID, Direction: "inbound", Peer: peerOut,
			StartedAt: time.Now().UnixMilli(), Status: StatusRinging,
		})
		// diagnóstico: mostra o account_id da sessão e quantos assinantes vão
		// receber. subs_matched inclui o painel (accountID 0); se um widget está
		// aberto na conta certa, ele entra no matched — senão cai em
		// subs_widget_other_acct (conta divergente) ou nem aparece (não conectou).
		acct, total, matched, otherAcct := s.mgr.broker.subscriberScope(s.id)
		s.log.Info("incoming call: broadcasting", "callID", c.CallID, "peer", c.PeerJid,
			"acct", acct, "subs_total", total, "subs_matched", matched, "subs_widget_other_acct", otherAcct)
		s.mgr.broker.emitIncoming(s.id, c.CallID, peerOut, phone, name, c.MediaType == core.CallMediaTypeVideo)
		// se um tronco SIP está registrado, toca essa chamada no ramal também. O
		// caller ID do SIP é o telefone resolvido; o LID cru só como último recurso
		// (o PBX mostraria um "número" que não dá para retornar).
		if s.mgr.sipInbound != nil {
			callerID := phone
			if callerID == "" {
				callerID = sipUserPart(c.PeerJid)
			}
			s.mgr.sipInbound(s, c.CallID, callerID)
		}
	}
	cm.OnStateChange = func(c *call.CallInfo) {
		if c.IsEnded() {
			// avisa o consumidor do WS (se abriu com ?events=1) antes de fechar.
			s.wsCallEvent(c.CallID, map[string]any{"type": "call-ended", "reason": string(c.StateData.EndReason)})
			if ac, ok := s.reg.get(c.CallID); ok && ac.rtpBridge != nil {
				ac.rtpBridge.NotifyEnded(string(c.StateData.EndReason))
			}
			s.removeCall(c.CallID)
			s.mgr.broker.endCall(c.CallID, string(c.StateData.EndReason))
			return
		}
		// espelha a mudança de estado no WS (connected/hold/etc.) para o consumidor.
		s.wsCallEvent(c.CallID, map[string]any{"type": "call-status", "status": mapStatus(c.StateData.State)})
		// SIP: quando a chamada WhatsApp fica ativa, libera o 200 OK do lado SIP.
		if c.IsActive() {
			if ac, ok := s.reg.get(c.CallID); ok {
				// atendida: marca e cancela o timeout de toque (não expirar).
				ac.answered.Store(true)
				s.reg.stopRingTimer(c.CallID)
				if ac.rtpBridge != nil {
					ac.rtpBridge.NotifyActive()
				}
			}
		}
		dir := "outbound"
		if c.Direction == core.CallDirectionIncoming {
			dir = "inbound"
		}
		existing, _ := s.mgr.broker.getCall(c.CallID)
		peerOut := s.callPeerOut(c.PeerJid)
		if peerOut == "" && c.CallerPn != "" {
			peerOut = digitsOnly(c.CallerPn)
		}
		rec := CallRecord{
			SessionID: s.id, CallID: c.CallID, Direction: dir, Peer: peerOut,
			StartedAt: time.Now().UnixMilli(), Status: mapStatus(c.StateData.State),
			Held: c.StateData.State == core.CallStateOnHold,
		}
		if existing != nil {
			rec.Owner = existing.Owner
			rec.StartedAt = existing.StartedAt
		}
		s.mgr.broker.upsertCall(rec)
	}
	cm.OnEnded = func(c *call.CallInfo) {
		s.wsCallEvent(c.CallID, map[string]any{"type": "call-ended", "reason": string(c.StateData.EndReason)})
		if ac, ok := s.reg.get(c.CallID); ok && ac.rtpBridge != nil {
			ac.rtpBridge.NotifyEnded(string(c.StateData.EndReason))
		}
		s.removeCall(c.CallID)
		s.mgr.broker.endCall(c.CallID, string(c.StateData.EndReason))
	}
	cm.OnPeerAudio = func(pcm16 []float32) {
		ac, ok := s.reg.get(callID)
		if !ok {
			return
		}
		// diagnóstico: conta sempre (resumo no fim da chamada); log por frame só em debug.
		n := atomic.AddUint64(&ac.peerAudioN, 1)
		if sipDebugEnabled {
			if n == 1 || n%500 == 0 {
				s.log.Info("peer audio (WhatsApp->consumidor)", "call_id", callID, "frames", n,
					"has_sip", ac.rtpBridge != nil, "has_ws", ac.wsBridge != nil, "has_webrtc", ac.bridge != nil, "samples", len(pcm16))
			}
		}
		// grava o lado do peer (WhatsApp) mesmo se o consumidor ainda não estiver pronto
		ac.recorder.writePeer(pcm16)
		// espiões ouvem o áudio original (sem o ganho de volume do atendente)
		ac.spies.feed(spySidePeer, pcm16)
		// volume da chamada: ganho aplicado só no que vai para o consumidor
		pcm16 = applyGain(pcm16, ac.volumeLevel())
		// ponte SIP (G.711 u-law): recebe o PCM 16kHz direto (chamada SIP não usa WS/WebRTC).
		if ac.rtpBridge != nil {
			_ = ac.rtpBridge.WritePCM(pcm16)
		}
		// ponte WebSocket: envia PCM16 direto, sem Opus (menos CPU/latência).
		if ws := ac.wsBridge; ws != nil {
			if ws.WritePCM(pcm16) == nil {
				atomic.AddUint64(&ac.toBrowserN, 1)
			}
			return
		}
		// ponte WebRTC (pion): o navegador espera Opus/RTP.
		if ac.bridge != nil && ac.browserOpus != nil {
			pcm48 := media.Upsample16to48(pcm16)
			opus, err := ac.browserOpus.Encode(pcm48)
			if err != nil || len(opus) == 0 {
				return
			}
			if ac.bridge.WriteOpus(opus, 60*time.Millisecond) == nil {
				atomic.AddUint64(&ac.toBrowserN, 1)
			}
		} else if ac.rtpBridge == nil {
			atomic.AddUint64(&ac.noBrowserN, 1)
		}
	}
	cm.OnPeerVideo = func(au []byte) {
		ac, ok := s.reg.get(callID)
		if !ok {
			return
		}
		ac.recorder.writePeerVideo(au)
		if ac.bridge == nil {
			return
		}
		_ = ac.bridge.WriteVideo(au)
	}
	cm.OnVideoUpgradeRequest = func(c *call.CallInfo) {
		s.mgr.broker.emitVideoState(s.id, c.CallID, "upgrade-request", c.StateData.PeerVideoOn,
			!c.StateData.VideoOff, c.StateData.VideoUpgradeIncoming, c.StateData.VideoUpgradeOutgoing,
			c.StateData.PeerVideoOrientation)
	}
	cm.OnVideoStateChanged = func(c *call.CallInfo) {
		s.mgr.broker.emitVideoState(s.id, c.CallID, "state", c.StateData.PeerVideoOn,
			!c.StateData.VideoOff, c.StateData.VideoUpgradeIncoming, c.StateData.VideoUpgradeOutgoing,
			c.StateData.PeerVideoOrientation)
	}
	cm.OnPeerMute = func(c *call.CallInfo) {
		s.mgr.broker.emitCallAction(s.id, c.CallID, "peer-mute", c.StateData.PeerAudioMuted)
		s.dispatchWebhook("call_peer_mute", map[string]any{"call_id": c.CallID, "muted": c.StateData.PeerAudioMuted})
	}
	cm.OnHandRaise = func(c *call.CallInfo) {
		s.mgr.broker.emitCallAction(s.id, c.CallID, "peer-hand", c.StateData.PeerHandRaised)
		s.dispatchWebhook("call_hand_raise", map[string]any{"call_id": c.CallID, "raised": c.StateData.PeerHandRaised})
	}
}

func (s *Session) startOutgoing(ctx context.Context, peer types.JID, isVideo, record bool) (string, error) {
	callID := signaling.GenerateCallID()
	// grava se a sessão está em modo gravação OU se esta chamada pediu (flag record)
	cm := s.createCall(callID, record || s.getRecording())
	if err := cm.StartCall(ctx, callID, peer, isVideo); err != nil {
		s.removeCall(callID)
		return "", err
	}
	return callID, nil
}

// fakeCall dispara um toque fantasma (offer + terminate após dur) sem estabelecer
// mídia. Usa um CallManager transiente NÃO registrado no reg: é fire-and-forget e
// não deve ocupar o slot de chamada real da sessão.
func (s *Session) fakeCall(ctx context.Context, peer types.JID, isVideo bool, dur time.Duration) (string, error) {
	cm := call.NewCallManager(wa.NewSocket(s.client), s.log)
	return cm.FakeCall(ctx, peer, isVideo, dur)
}

func (s *Session) callForEvent(from types.JID, data *waBinary.Node) (*activeCall, bool) {
	callID := callIDFromNode(wrapCall(from, data))
	if callID == "" {
		return nil, false
	}
	return s.reg.get(callID)
}

// ringTimeoutSecs: segundos até expirar uma chamada de entrada que fica tocando
// e NUNCA recebe encerramento do WhatsApp (perdida/cancelada antes de conectar,
// queda de rede). Sem isso a chamada ficava pendurada pra sempre, entupindo o
// limite (WACALLS_MAX_CALLS) e fazendo novas chamadas serem recusadas sozinhas —
// só um restart do processo liberava. 0 desliga o timeout.
var ringTimeoutSecs = envInt("WACALLS_RING_TIMEOUT_SECONDS", 60)

func (s *Session) onIncomingOffer(ctx context.Context, evt *events.CallOffer) {
	node := wrapCall(evt.From, evt.Data)
	callID := callIDFromNode(node)
	if callID == "" {
		return
	}
	// Convite de chamada em GRUPO (somos membro do grupo que outro número ligou):
	// não é chamada 1:1 — não cria call, não responde preaccept, não emite
	// "incoming" nem arma reject por timeout. Ver isGroupCallOffer.
	if g := groupJIDFromOffer(node); g != "" {
		s.log.Info("convite de chamada em grupo recebido; ignorado no fluxo 1:1",
			"call_id", callID, "from", evt.From.String(), "group_jid", g)
		return
	}
	// Oferta reenviada da fila offline depois de uma reconexão: a chamada já
	// acabou (o terminate vem logo atrás). Não toca, como o WhatsApp Web
	// (porte do meowcaller #68; o whatsmeow não expõe o "e", usamos o "t").
	if offerTooOld(evt.Timestamp, time.Now()) {
		s.log.Info("oferta antiga da fila offline ignorada", "call_id", callID,
			"from", evt.From.String(), "age", time.Since(evt.Timestamp).Round(time.Second).String())
		return
	}
	if max := s.mgr.maxCalls; max > 0 && s.activeCallCount() >= max {
		s.rejectOffer(ctx, node, evt.From)
		return
	}
	cm := s.createCall(callID, s.getRecording())
	// O whatsmeow engole panic do handler de evento (logger Noop): sem isto a
	// chamada ficaria no registro sem timer de toque (chamada fantasma ocupando
	// vaga de WACALLS_MAX_CALLS).
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("panic ao tratar oferta de chamada; descartando", "call_id", callID,
				"panic", r, "stack", string(debug.Stack()))
			s.removeCall(callID)
			s.mgr.broker.endCall(callID, "error")
		}
	}()
	// telefone real do chamador: o offer traz caller_pn em CallCreatorAlt quando o
	// creator é LID; ou o próprio CallCreator já é PN. Evita "desconhecido" sem
	// depender do mapa local de LID (bug 01/10).
	callerPn := ""
	if evt.CallCreator.Server == types.DefaultUserServer {
		callerPn = evt.CallCreator.User
	} else if evt.CallCreatorAlt.Server == types.DefaultUserServer {
		callerPn = evt.CallCreatorAlt.User
	}
	cm.HandleCallOffer(ctx, node, evt.From, callerPn)
	s.armRingTimeout(callID)
}

// staleOfferAge: oferta mais velha que isto veio da fila offline e não toca. O
// WhatsApp Web usa 30 s de fila; 60 s dá folga para relógio levemente fora.
const staleOfferAge = 60 * time.Second

func offerTooOld(ts, now time.Time) bool {
	return !ts.IsZero() && now.Sub(ts) > staleOfferAge
}

// armRingTimeout agenda a expiração da chamada tocando (ver ringTimeoutSecs). É
// cancelado quando a chamada é atendida (OnStateChange ativo) ou encerra
// (removeCall/drain param o timer).
func (s *Session) armRingTimeout(callID string) {
	if ringTimeoutSecs <= 0 {
		return
	}
	t := time.AfterFunc(time.Duration(ringTimeoutSecs)*time.Second, func() {
		s.expireRingingCall(callID)
	})
	s.reg.setRingTimer(callID, t)
}

// expireRingingCall encerra uma chamada que ficou tocando além do timeout sem
// nunca ter sido atendida nem recebido encerramento. Recusa no WhatsApp, avisa
// TODOS os assinantes (call-ended) e libera a vaga.
func (s *Session) expireRingingCall(callID string) {
	ac, ok := s.reg.get(callID)
	if !ok {
		return // já encerrou normalmente
	}
	if ac.answered.Load() {
		return // atendida (corrida com o timer): não expira
	}
	s.log.Info("chamada expirada por timeout de toque (nunca recebeu encerramento do WhatsApp)",
		"call_id", callID, "timeout_s", ringTimeoutSecs)
	_ = ac.cm.RejectCall(s.mgr.appCtx, callID, core.EndCallReasonTimeout)
	s.removeCall(callID)
	s.mgr.broker.endCall(callID, string(core.EndCallReasonTimeout))
}

func (s *Session) rejectOffer(ctx context.Context, node *waBinary.Node, from types.JID) {
	info := signaling.ExtractNodeInfo(node)
	if info == nil {
		return
	}
	creator := wanode.AttrString(info.InnerNode.Attrs, "call-creator")
	if creator == "" {
		creator = from.String()
	}
	sock := wa.NewSocket(s.client)
	own := sock.OwnLID()
	if from.Server == types.DefaultUserServer {
		own = sock.OwnPN()
	}
	reject := signaling.BuildRejectStanza(from, info.CallID, wanode.MustJID(creator), own)
	_ = sock.SendNode(ctx, reject)
	s.log.Info("inbound call rejected: session at capacity", "call_id", info.CallID)
}

// maybeMarkRead confirma leitura automática das mensagens recebidas quando
// read_messages está ligado nas opções da sessão ou na config do Chatwoot
// (paridade com a Evolution).
func (s *Session) maybeMarkRead(ctx context.Context, evt *events.Message) {
	if !s.readMessagesEnabled() || evt.Info.IsFromMe {
		return
	}
	// não faz sentido/formato p/ newsletters e status/broadcast
	if evt.Info.Chat.Server == types.NewsletterServer || evt.Info.Chat.Server == types.BroadcastServer {
		return
	}
	go func() {
		err := s.client.MarkRead(ctx, []types.MessageID{evt.Info.ID}, evt.Info.Timestamp, evt.Info.Chat, evt.Info.Sender)
		if err != nil {
			s.log.Debug("read_messages: mark read failed", "err", err)
		}
	}()
}

func (s *Session) handleEvent(rawEvt any) {
	ctx := context.Background()
	switch rawEvt.(type) {
	case *events.Disconnected, *events.KeepAliveTimeout, *events.KeepAliveRestored, *events.ConnectFailure, *events.LoggedOut, *events.StreamReplaced:
	default:
		s.markInbound() // algo chegou do servidor (vigia de sessão zumbi)
	}
	switch evt := rawEvt.(type) {
	case *events.ConnectFailure:
		s.handleConnectFailure(evt)
	case *events.Connected:
		s.onConnectedHealth()
		if id := s.client.Store.ID; id != nil {
			_ = s.mgr.store.setJID(s.mgr.appCtx, s.id, id.String())
		}
		s.setAuth(AuthSnapshot{State: "open", Paired: true})
		// reconectou: rearma o aviso de queda para a próxima desconexão real.
		s.mu.Lock()
		s.downAlerted = false
		s.mu.Unlock()
		// Marca o dispositivo como ativo no WhatsApp (atualiza a "última sessão
		// ativa"). Sem enviar presença available, o WhatsApp trata o companion
		// como inativo e agenda a remoção por inatividade ("Será desconectado
		// hoje"), mesmo com o bridge conectado 24/7. No primeiro pareamento o
		// pushname pode não ter chegado ainda (SendPresence -> ErrNoPushName);
		// nesse caso o reenvio ocorre no evento PushNameSetting abaixo.
		go s.keepPresenceActive(ctx)
		s.refreshMessageCappingSoon(15 * time.Second)
	case *events.AppStateSyncComplete:
		// Pareamento novo: o pushname real só chega no full sync do
		// critical_block, que não emite PushNameSetting.
		if evt.Name == appstate.WAPatchCriticalBlock {
			go s.keepPresenceActive(ctx)
		}
	case *events.PushNameSetting:
		// O pushname chegou (às vezes depois do Connected): reenvia a presença,
		// pois SendPresence falha enquanto o nome não está no store.
		go s.keepPresenceActive(ctx)
	case *events.LoggedOut:
		s.setAuth(AuthSnapshot{State: "logged_out", Paired: false})
		go s.notifyDisconnected("desconectada (o aparelho desvinculou este dispositivo)",
			"Reconecte lendo o QR no painel do AstraCalls para voltar a enviar e receber.")
	case *events.StreamReplaced:
		go s.notifyDisconnected("substituída por outra conexão do mesmo número",
			"Se não foi proposital, reconecte pelo painel do AstraCalls.")
	case *events.TemporaryBan:
		go s.notifyDisconnected("bloqueada temporariamente pelo WhatsApp ("+evt.String()+")",
			"Aguarde o fim do bloqueio e evite disparos em massa.")
	case *events.ClientOutdated:
		go s.notifyDisconnected("recusada pelo WhatsApp: cliente desatualizado",
			"É necessário atualizar o AstraCalls. Avise o suporte técnico.")
	case *events.NotifyAccountReachoutTimelock:
		// Restrição/time-lock (shadow-ban 463): o WhatsApp limita o alcance do número
		// (mensagem/chamada "somem" em silêncio). Único sinal programático da restrição.
		go s.handleReachoutTimelock(evt)
		s.refreshMessageCappingSoon(2 * time.Second)
	case *events.Message:
		if s.alreadyDelivered(evt) {
			return
		}
		s.markUnavailableRecovered(evt)
		assoc := unwrapAssociatedChild(evt)
		if s.log.Enabled(context.Background(), slog.LevelDebug) {
			s.log.Debug("mensagem recebida", "id", evt.Info.ID, "chat", evt.Info.Chat.String(),
				"mediatype", evt.Info.MediaType, "type", evt.Info.Type, "assoc", assoc.String(),
				"fields", messageFields(evt.Message))
		}
		if unsupportedMedia(evt) {
			s.log.Warn("mídia recebida em formato não reconhecido", "id", evt.Info.ID,
				"chat", evt.Info.Chat.String(), "mediatype", evt.Info.MediaType,
				"fields", messageFields(evt.Message), "raw_fields", messageFields(evt.RawMessage))
		}
		if isDualUploadCopy(assoc) {
			// cópia HD/original de mídia já entregue: só registra (sem webhook/Chatwoot duplicado)
			s.log.Info("cópia HD/original de mídia já recebida; ignorada", "id", evt.Info.ID, "assoc", assoc.String())
			return
		}
		switch {
		case isMetaAIEvent(evt):
			s.handleMetaAIEvent(evt) // conversa com a Meta AI: fora do Chatwoot/webhook
		case evt.Message.GetPollUpdateMessage() != nil:
			go s.handleIncomingPollVote(evt) // voto em enquete (decodifica + encaminha)
		case evt.Message.GetEncEventResponseMessage() != nil:
			go s.handleIncomingEventResponse(evt) // RSVP de evento (decodifica + encaminha)
		case evt.Message.GetReactionMessage() != nil || evt.Message.GetEncReactionMessage() != nil:
			go s.handleIncomingReaction(evt) // reação (emoji) numa mensagem
		case evt.Message.GetSecretEncryptedMessage() != nil:
			go s.handleIncomingSecretEdit(evt) // edição criptografada (decifra + reflete)
		case isRevokeMessage(evt.Message):
			go s.handleIncomingRevoke(evt) // mensagem apagada p/ todos -> evento `deleted`
		default:
			s.storeMessageEvent(evt)
			s.dispatchWebhook("message", s.messagePayload(evt))
			// resposta de formulário nativo do app Business → evento com os campos
			if ir := evt.Message.GetInteractiveResponseMessage(); ir != nil && !evt.Info.IsFromMe {
				if fr, ok := parseNativeFormResponse(ir); ok {
					s.dispatchWebhook("form_response", map[string]any{
						"source": "native", "from": s.callPeerOut(evt.Info.Sender.String()), "messageId": evt.Info.ID,
						"flowId": fr.FlowID, "flowName": fr.FlowName, "flowToken": fr.FlowToken,
						"title": fr.Title, "answers": fr.Answers, "fields": fr.Fields,
					})
				}
			}
			go s.chatwootPushIncoming(evt)
			s.maybeMarkRead(ctx, evt)
		}
	case *events.HistorySync:
		// conversas antigas que o WhatsApp envia ao parear: grava no histórico (base
		// das rotas de chats e das âncoras do import sob demanda) e importa pro Chatwoot
		go func() {
			s.storeHistorySync(evt.Data)
			s.importHistorySync(evt.Data)
		}()
	case *events.GroupInfo:
		if evt.Name != nil {
			s.updateGroupName(evt.JID, evt.Name.Name)
		}
		// entrou/saiu/promoveu no grupo -> webhook + nota no Chatwoot
		go s.handleGroupSystemEvent(evt)
	case *events.UndecryptableMessage:
		// visualização única chega como placeholder "unavailable" — o WhatsApp não
		// libera o conteúdo p/ dispositivos vinculados. Avisa o atendente/webhook.
		if evt.IsUnavailable && evt.UnavailableType == events.UnavailableTypeViewOnce {
			go s.handleUnavailableViewOnce(evt)
		} else if evt.IsUnavailable {
			// chat restrito / conteúdo não entregue ao aparelho conectado
			go s.handleUnavailableOther(evt)
		}
	case *events.Receipt:
		s.dispatchWebhook("receipt", map[string]any{
			"chat": evt.Chat.String(), "sender": evt.Sender.String(),
			"type": string(evt.Type), "ids": evt.MessageIDs,
			"timestamp": evt.Timestamp.UnixMilli(),
		})
	case *events.CallOffer:
		s.onIncomingOffer(ctx, evt)
	case *events.CallAccept:
		if ac, ok := s.callForEvent(evt.From, evt.Data); ok {
			ac.cm.HandleCallAccept(ctx, wrapCall(evt.From, evt.Data), evt.From)
		}
	case *events.CallTransport:
		if ac, ok := s.callForEvent(evt.From, evt.Data); ok {
			ac.cm.HandleCallTransport(ctx, wrapCall(evt.From, evt.Data), evt.From)
		}
	case *events.CallTerminate:
		if ac, ok := s.callForEvent(evt.From, evt.Data); ok {
			ac.cm.HandleCallTerminate(wrapCall(evt.From, evt.Data))
		}
	case *events.CallReject:
		if ac, ok := s.callForEvent(evt.From, evt.Data); ok {
			ac.cm.HandleCallTerminate(wrapCall(evt.From, evt.Data))
		}
	case *events.UnknownCallEvent:
		// stanzas de call sem evento tipado no whatsmeow — hoje o que nos interessa é
		// o <video state=N> de upgrade/downgrade mid-call.
		s.handleUnknownCall(ctx, evt)
	}
}

func (s *Session) handleUnknownCall(ctx context.Context, evt *events.UnknownCallEvent) {
	if evt.Node == nil {
		return
	}
	// Chamada em GRUPO (experimental): eventos de controle (group_update/enc_rekey)
	// não entram no registro de chamadas 1:1 e podem não ter callID no formato do
	// callIDFromNode — por isso roteamos ANTES do early-return. O manager decide.
	if s.routeGroupUnknownCall(ctx, evt.Node) {
		return
	}
	callID := callIDFromNode(evt.Node)
	if callID == "" {
		return
	}
	ac, ok := s.reg.get(callID)
	if !ok {
		return
	}
	// O whatsmeow só emite CallTerminate/CallReject tipado quando o <call> tem UM
	// filho só; quando a chamada é atendida/encerrada em outro device (ex.: o
	// celular), o WhatsApp às vezes manda o <terminate>/<reject> junto com outros
	// nós (relaylatency etc.), e isso cai aqui como UnknownCallEvent — antes era
	// ignorado, então a chamada nunca encerrava (ringtone preso nos atendentes e
	// vaga presa no limite de chamadas). Agora tratamos como terminal.
	if nodeHasTerminalCall(evt.Node) {
		s.log.Info("call encerrada em outro device (terminal via UnknownCallEvent)", "call_id", callID)
		ac.cm.HandleCallTerminate(evt.Node) // → OnEnded → broker.endCall (avisa TODOS) + removeCall
		return
	}
	// Roteia por tipo de nó interno: mute_v2 e raise_hand (portados do zapo) têm
	// handlers próprios; o resto segue pro tratamento de vídeo.
	switch info := signaling.ExtractNodeInfo(evt.Node); {
	case info != nil && info.Tag == "mute_v2":
		ac.cm.HandleMuteV2(ctx, evt.Node)
	case info != nil && (info.Tag == "user_action" || info.Tag == "raise_hand"):
		ac.cm.HandleRaiseHand(ctx, evt.Node)
	default:
		ac.cm.HandleVideoState(ctx, evt.Node)
	}
}

// nodeHasTerminalCall diz se um <call> traz um <terminate> ou <reject> entre os
// filhos (a chamada saiu do estado tocando: atendida/recusada/encerrada alhures).
func nodeHasTerminalCall(node *waBinary.Node) bool {
	for _, c := range node.GetChildren() {
		if c.Tag == "terminate" || c.Tag == "reject" {
			return true
		}
	}
	return false
}

func (s *Session) connect(ctx context.Context) error {
	s.applyProxy()
	if s.client.Store.ID != nil {
		return s.client.Connect()
	}
	return s.startPairing(ctx)
}

func (s *Session) startPairing(ctx context.Context) error {
	s.applyProxy()
	qrChan, err := s.client.GetQRChannel(ctx)
	if err != nil {
		return err
	}
	if err := s.client.Connect(); err != nil {
		return err
	}
	go func() {
		for evt := range qrChan {
			switch evt.Event {
			case "code":
				s.log.Info("scan the QR code to pair this session")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
				s.setAuth(AuthSnapshot{State: "qr", QR: evt.Code})
				s.mgr.broker.emitSessionQR(s.id, evt.Code)
			case "success":
				if id := s.client.Store.ID; id != nil {
					_ = s.mgr.store.setJID(s.mgr.appCtx, s.id, id.String())
				}
				s.setAuth(AuthSnapshot{State: "open", Paired: true})
			case "timeout":
				s.setAuth(AuthSnapshot{State: "logged_out", Paired: false})
			case "passkey-request":
				// conta com passkey: o WhatsApp exige uma prova WebAuthn do dono.
				// Expõe o desafio pro front (que delega ao autenticador via extensão)
				// e recebe a assinatura de volta em POST .../pair-passkey.
				s.setPasskeyChallenge(evt.PasskeyRequest.PublicKey)
			case "passkey-confirmation":
				// handoff manual: confirma o código exibido no WhatsApp do dono.
				if err := s.client.SendPasskeyConfirmation(s.mgr.appCtx); err != nil {
					s.log.Warn("passkey: confirmação falhou", "err", err)
				}
			case "error":
				s.log.Warn("pareamento: erro", "err", evt.Error)
			}
		}
	}()
	return nil
}

// setPasskeyChallenge serializa o desafio WebAuthn e o publica no estado de auth
// (via SSE), no mesmo modelo do QR. O front repassa esse objeto ao autenticador
// (navigator.credentials.get) na origem web.whatsapp.com através da extensão.
func (s *Session) setPasskeyChallenge(pk *types.WebAuthnPublicKey) {
	if pk == nil {
		return
	}
	raw, err := json.Marshal(pk)
	if err != nil {
		s.log.Warn("passkey: falha ao serializar desafio", "err", err)
		return
	}
	s.setAuth(AuthSnapshot{State: "passkey_request", Passkey: raw})
}

// startPhonePairing conecta um device novo e solicita um código de pareamento
// por telefone (o usuário digita o código no WhatsApp: Aparelhos conectados ->
// Conectar com número). O sucesso chega depois via events.Connected.
func (s *Session) startPhonePairing(ctx context.Context, phone string) (string, error) {
	s.applyProxy()
	if err := s.client.Connect(); err != nil {
		return "", err
	}
	// O nome de exibição PRECISA ser "Navegador (SO)" com navegador/SO comuns: o
	// servidor valida e devolve <error code="400" text="bad-request"/> pra
	// qualquer outra coisa (era "AstraCalls" e o código nunca era gerado).
	code, err := s.client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		return "", err
	}
	s.setAuth(AuthSnapshot{State: "pairing_code", Code: code})
	return code, nil
}

func (s *Session) setAuth(a AuthSnapshot) {
	s.mu.Lock()
	s.auth = a
	s.mu.Unlock()
	s.mgr.broker.emitAuthState(s.id, a)
	s.mgr.broker.emitSessionList(s.mgr.infos())
}

// notifyDisconnected avisa — UMA vez por queda — que a sessão do WhatsApp caiu:
// dispara o webhook "session_status" e posta um alerta na inbox do Chatwoot para
// o atendente ver que precisa reconectar. reason descreve o que houve; action é a
// instrução. O guard downAlerted (resetado em events.Connected) evita repetição.
func (s *Session) notifyDisconnected(reason, action string) {
	s.mu.Lock()
	if s.downAlerted {
		s.mu.Unlock()
		return
	}
	s.downAlerted = true
	s.mu.Unlock()

	s.log.Warn("sessão do WhatsApp desconectada — avisando", "reason", reason)
	s.dispatchWebhook("session_status", map[string]any{
		"status": "disconnected", "reason": reason, "session": s.id, "name": s.name,
	})
	text := "⚠️ *AstraCalls — WhatsApp desconectado*\n" +
		"A sessão *" + s.name + "* foi " + reason + ".\n" + action
	s.chatwootAlert(text)
}

func (s *Session) info() SessionInfo {
	jid := ""
	if id := s.client.Store.ID; id != nil {
		jid = id.String()
	}
	s.mu.Lock()
	a := s.auth
	rec := s.recording
	if jid != "" {
		s.lastJID = jid // enquanto conectado, memoriza o número atual
	}
	last := s.lastJID
	extEnabled := s.SIPExtEnabled
	extHost := s.SIPExtHost
	extPort := s.SIPExtPort
	extUser := s.SIPExtUser
	extPass := s.SIPExtPass
	extDest := s.SIPExtDest
	extProxy := s.SIPExtProxy
	inboundMode := s.SIPAgent.mode()
	extStatus := s.sipExtStatus
	extErr := s.sipExtError
	s.mu.Unlock()
	return SessionInfo{
		ID: s.id, Name: s.name, JID: jid, LastJID: last, State: a.State,
		Paired: a.Paired || jid != "", Recording: rec,
		SIPUser: s.SIPUser, SIPPass: s.SIPPass, SIPURL: s.SIPURL,
		SIPExtEnabled: extEnabled, SIPExtHost: extHost, SIPExtPort: extPort,
		SIPExtUser: extUser, SIPExtPass: extPass, SIPExtDest: extDest, SIPExtProxy: extProxy,
		SIPExtStatus: extStatus, SIPExtError: extErr, SIPExtInboundMode: inboundMode,
		LinkedDevices: s.linkedDeviceCount(), Warnings: s.warnings(),
	}
}

func (s *Session) setBridge(callID string, b *Bridge, oc media.Codec) {
	oldB, oldOC, oldWS, found := s.reg.setBridgeExclusive(callID, b, oc)
	if found {
		s.reattached(callID)
	}
	if oldWS != nil {
		oldWS.DisableTerminate()
		oldWS.Close()
	}
	if !found {
		b.Close()
		if oc != nil {
			oc.Close()
		}
		return
	}
	if oldB != nil {
		// A ponte nova assume o mesmo leg: fechar a antiga NÃO pode encerrar a chamada
		// (senão o swap de renegociação/transferência derruba tudo via OnTerminalICE).
		oldB.DisableTerminate()
		oldB.Close()
	}
	if oldOC != nil {
		oldOC.Close()
	}
}

func (s *Session) removeCall(callID string) {
	ac, ok := s.reg.remove(callID)
	if !ok {
		return
	}
	s.log.Info("call media stats (navegador)", "call_id", callID,
		"peer_frames", atomic.LoadUint64(&ac.peerAudioN), "to_browser", atomic.LoadUint64(&ac.toBrowserN),
		"no_bridge", atomic.LoadUint64(&ac.noBrowserN), "webrtc", ac.bridge != nil, "ws", ac.wsBridge != nil)
	s.finalizeRecording(ac)
	ac.spies.closeAll()
	if c := ac.consult.Swap(nil); c != nil {
		c.close()
	}
	if ac.bridge != nil {
		ac.bridge.Close()
	}
	if ac.wsBridge != nil {
		ac.wsBridge.Close()
	}
	if ac.browserOpus != nil {
		ac.browserOpus.Close()
	}
	if ac.rtpBridge != nil {
		ac.rtpBridge.Close()
	}
}

// finalizeRecording encerra a gravação (encode MP3) e entrega o áudio (Chatwoot
// + webhook). Roda em goroutine pois o encode (ffmpeg) é lento e não pode segurar
// o teardown. finish() é idempotente, então é seguro chamar pelos dois caminhos
// de término (removeCall / teardownAllCalls).
func (s *Session) finalizeRecording(ac *activeCall) {
	if ac == nil || ac.recorder == nil {
		return
	}
	rec := ac.recorder
	callID := rec.callID
	peer := ""
	if cr, ok := s.mgr.broker.getCall(callID); ok && cr != nil {
		peer = cr.Peer
	}
	go func() {
		path, seconds, ok := rec.finish()
		if !ok {
			return
		}
		s.onRecordingReady(callID, peer, path, seconds, rec.videos)
	}()
}

func (s *Session) terminateCall(callID string, reason core.EndCallReason) {
	ac, ok := s.reg.get(callID)
	if !ok {
		return
	}
	_ = ac.cm.EndCall(context.Background(), reason)
}

func (s *Session) teardownAllCalls() {
	for _, ac := range s.reg.drain() {
		_ = ac.cm.EndCall(context.Background(), core.EndCallReasonUserEnded)
		s.finalizeRecording(ac)
		ac.spies.closeAll()
		if ac.bridge != nil {
			ac.bridge.Close()
		}
		if ac.wsBridge != nil {
			ac.wsBridge.Close()
		}
		if ac.browserOpus != nil {
			ac.browserOpus.Close()
		}
	}
}

// wsCallEvent envia um evento de ciclo de vida ao consumidor da ponte WebSocket
// da chamada (só surte efeito se ele abriu o socket com ?events=1). No-op quando
// não há ponte WS ativa naquela chamada.
func (s *Session) wsCallEvent(callID string, ev map[string]any) {
	if ac, ok := s.reg.get(callID); ok && ac.wsBridge != nil {
		ac.wsBridge.SendEvent(ev)
	}
}

// setWSBridge registra uma ponte WebSocket na chamada ativa. Usa o mesmo
// mecanismo de setBridge: fecha a ponte anterior (WebRTC ou WS) sem disparar
// o encerramento da chamada (DisableTerminate).
func (s *Session) setWSBridge(callID string, b *wsBridge, oc media.Codec) {
	oldWSB, oldB, oldOC, found := s.reg.setWSBridge(callID, b, oc)
	if found {
		s.reattached(callID)
	}
	if !found {
		b.Close()
		if oc != nil {
			oc.Close()
		}
		return
	}
	if oldB != nil {
		oldB.DisableTerminate()
		oldB.Close()
	}
	if oldWSB != nil {
		oldWSB.DisableTerminate()
		oldWSB.Close()
	}
	if oldOC != nil {
		oldOC.Close()
	}
}

func (s *Session) replaceClient(client *whatsmeow.Client) {
	s.teardownAllCalls()
	s.client.Disconnect()
	s.client = client
	configureClient(client)
	client.AddEventHandler(s.handleEvent)
}

// unifiedSessionInterval é o intervalo mínimo entre envios do "unified_session"
// ao conectar. O WhatsApp Web manda esse sinal a cada conexão (além do
// pareamento e da presença available, que o whatsmeow já cobre); sem ele o
// aparelho foge do padrão de um cliente oficial. 0 desliga o envio na conexão.
var unifiedSessionInterval = time.Duration(envInt("WACALLS_UNIFIED_SESSION_MINUTES", 5)) * time.Minute

// configureClient aplica as opções do whatsmeow comuns a todo client de sessão.
func configureClient(client *whatsmeow.Client) {
	client.UnifiedSessionInterval = unifiedSessionInterval
	// Mensagem que chega como <unavailable/> (o celular de quem envia não gerou
	// a cópia cifrada p/ este aparelho): pede ao celular da conta o reenvio
	// (PLACEHOLDER_MESSAGE_RESEND), como o WhatsApp Web faz no "Aguardando
	// mensagem". Ela volta como events.Message comum, com ID e horário originais.
	client.AutomaticMessageRerequestFromPhone = phoneResendEnabled
}

func (s *Session) shutdown() {
	s.teardownAllCalls()
	s.client.Disconnect()
	if s.waDB != nil {
		_ = s.waDB.Close()
	}
}

func mapStatus(state core.CallState) CallStatus {
	switch state {
	case core.CallStateActive, core.CallStateOnHold:
		return StatusConnected // em espera ainda é uma chamada conectada (flag held à parte)
	case core.CallStateEnded:
		return StatusEnded
	case core.CallStateInitiating:
		return StatusStarting
	default:
		return StatusRinging
	}
}

// sipStartCall dispara uma chamada WhatsApp de saída a partir de um INVITE SIP.
func (s *Session) sipStartCall(ctx context.Context, phone string, isVideo bool) (string, error) {
	phone = strings.TrimSpace(phone)
	phone = strings.TrimPrefix(phone, "+")
	var cleaned strings.Builder
	for _, c := range phone {
		if c >= '0' && c <= '9' {
			cleaned.WriteRune(c)
		}
	}
	peer := types.NewJID(cleaned.String(), types.DefaultUserServer)
	// chamada originada por SIP: grava conforme o modo de gravação da sessão.
	return s.startOutgoing(ctx, peer, isVideo, false)
}

// sipExtConfig é um snapshot da configuração do modelo 2 (registro em PBX externo).
type sipExtConfig struct {
	Enabled bool
	Host    string
	Port    int
	User    string
	Pass    string
	Dest    string
	Proxy   string // outbound proxy (host[:porta]); vazio = usa Host
	Agent   sipAgentOpts
}

// Modos do INVITE entrante (campo inboundMode da config SIP da sessão).
const (
	sipInboundOriginate = "originate" // padrão: disca no WhatsApp p/ o número do Request-URI
	sipInboundAgent     = "agent"     // atende e entrega ao agente de voz (SSE + WS pcm16)
	sipInboundAuto      = "auto"      // agent se ligaram p/ o próprio ramal; senão originate
)

// sipAgentOpts são as opções extras do modelo 2 (persistidas como JSON em
// sip_ext_opts): modo agente e o usuário de autenticação.
type sipAgentOpts struct {
	// AuthUser é o usuário do digest quando difere do ramal (3CX: "Authentication
	// ID"; alguns provedores: "auth username"). Vazio = usa o próprio ramal.
	AuthUser    string `json:"authUser,omitempty"`
	InboundMode string `json:"inboundMode,omitempty"`
	AutoAnswer  bool   `json:"agentAutoAnswer,omitempty"`
	RingTimeout int    `json:"agentRingTimeoutSeconds,omitempty"`
}

// authUser é o usuário do digest: o Auth ID, se informado, senão o ramal.
func (c sipExtConfig) authUser() string {
	if u := strings.TrimSpace(c.Agent.AuthUser); u != "" {
		return u
	}
	return c.User
}

func (o sipAgentOpts) mode() string {
	switch o.InboundMode {
	case sipInboundAgent, sipInboundAuto:
		return o.InboundMode
	}
	return sipInboundOriginate
}

func (o sipAgentOpts) ringTimeout() time.Duration {
	if o.RingTimeout > 0 {
		return time.Duration(o.RingTimeout) * time.Second
	}
	if ringTimeoutSecs > 0 {
		return time.Duration(ringTimeoutSecs) * time.Second
	}
	return 60 * time.Second
}

func (s *Session) sipExtSnapshot() sipExtConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sipExtConfig{
		Enabled: s.SIPExtEnabled, Host: s.SIPExtHost, Port: s.SIPExtPort,
		User: s.SIPExtUser, Pass: s.SIPExtPass, Dest: s.SIPExtDest, Proxy: s.SIPExtProxy,
		Agent: s.SIPAgent,
	}
}

func (s *Session) setSIPExt(c sipExtConfig) {
	s.mu.Lock()
	s.SIPExtEnabled = c.Enabled
	s.SIPExtHost = c.Host
	s.SIPExtPort = c.Port
	s.SIPExtUser = c.User
	s.SIPExtPass = c.Pass
	s.SIPExtDest = c.Dest
	s.SIPExtProxy = c.Proxy
	s.SIPAgent = c.Agent
	s.mu.Unlock()
}

func (s *Session) setSIPExtStatus(state, errMsg string) {
	s.mu.Lock()
	s.sipExtStatus = state
	s.sipExtError = errMsg
	s.mu.Unlock()
}

// activeCallCount soma as chamadas WhatsApp e as do modo agente SIP da sessão
// (as duas dividem o limite WACALLS_MAX_CALLS).
func (s *Session) activeCallCount() int {
	n := s.reg.count()
	if s.mgr != nil && s.mgr.sipAgentCount != nil {
		n += s.mgr.sipAgentCount(s.id)
	}
	return n
}

func (s *Session) terminateCallByID(callID string) {
	ac, ok := s.reg.get(callID)
	if !ok {
		return
	}
	_ = ac.cm.EndCall(context.Background(), core.EndCallReasonUserEnded)
}

// declineRingingCall encerra no WhatsApp uma chamada que o ramal SIP recusou
// (486/603) ou não atendeu. Ainda tocando, precisa de <reject>: o <terminate> do
// EndCall é ignorado antes do aceite e o celular de quem ligou seguia chamando.
func (s *Session) declineRingingCall(callID string, reason core.EndCallReason) {
	ac, ok := s.reg.get(callID)
	if !ok {
		return
	}
	if ac.answered.Load() {
		_ = ac.cm.EndCall(context.Background(), core.EndCallReasonUserEnded)
		return
	}
	_ = ac.cm.RejectCall(s.mgr.appCtx, callID, reason)
	s.removeCall(callID)
	s.mgr.broker.endCall(callID, string(reason))
}

func (s *Session) setRTPBridge(callID string, b *SIPRTPBridge) {
	oldB, found := s.reg.setRTPBridge(callID, b)
	if !found {
		b.Close()
		return
	}
	if oldB != nil {
		oldB.Close()
	}
}

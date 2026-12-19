package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Integração com Chatwoot (canal API), inspirada no app chatwoot do WAHA.
// Mapeia o contato Chatwoot <-> chat do WhatsApp via custom attribute.

const cwChatIDAttr = "wacalls_chat_id"

// isGroupChatID diz se um identifier/chatID é de um grupo (@g.us). Usado para não
// reutilizar contatos de grupo legado em conversas 1:1 (fix @diegotiemann, PR #11).
func isGroupChatID(id string) bool {
	return strings.HasSuffix(id, "@g.us")
}

type ChatwootConfig struct {
	URL             string `json:"url"`
	AccountID       int    `json:"account_id"`
	AccountToken    string `json:"account_token"`
	InboxID         int    `json:"inbox_id"`
	InboxIdentifier string `json:"inbox_identifier"`
	// Groups: quando true, mensagens de GRUPO também abrem/atualizam uma conversa
	// no Chatwoot (o "contato" é o próprio grupo; cada mensagem é prefixada com o
	// autor). Channels: idem para CANAIS (newsletters).
	Groups   bool `json:"groups"`
	Channels bool `json:"channels"`
	// GroupsSkipIncoming: quando true (com Groups ligado), o AstraCalls NÃO reflete as
	// mensagens dos OUTROS membros do grupo — só posta as peças que costumam faltar:
	// as mensagens que a conta manda pelo aparelho (nota privada) e os avisos de
	// entrada/saída/admin. Útil quando outra fonte já traz as mensagens do grupo pro
	// mesmo inbox (evita duplicação).
	GroupsSkipIncoming bool `json:"groups_skip_incoming"`
	// SignMsg: quando true, toda mensagem de SAÍDA (agente → cliente) sai no WhatsApp
	// com o nome do atendente prefixado (*Nome*\n...). O nome NÃO fica salvo na conversa
	// do Chatwoot, é adicionado só na hora de enviar. Paridade com o signMsg da Evolution.
	SignMsg bool `json:"sign_msg"`
	// AlwaysOnline: mantido por compatibilidade. A presença "available" agora é
	// enviada por padrão em toda (re)conexão e reforçada periodicamente, para o
	// WhatsApp não remover o dispositivo por inatividade — independente deste flag.
	// ReadMessages: confirma leitura automática das mensagens recebidas (envia
	// recibo de leitura ao receber).
	AlwaysOnline bool `json:"always_online"`
	ReadMessages bool `json:"read_messages"`
	// MirrorAPI: quando true, as mensagens enviadas pela API do AstraCalls (ex.: n8n)
	// também aparecem no Chatwoot como NOTA PRIVADA — mesmo tratamento que as enviadas
	// pelo aparelho. Assim o atendente vê o que foi disparado por fora. As mensagens
	// do agente do Chatwoot nunca entram aqui (já estão na conversa).
	MirrorAPI bool `json:"mirror_api"`
	// RecordVideo: com a gravação da conta ligada, grava também o VÍDEO do
	// interlocutor nas ligações de vídeo — MP4 (vídeo + áudio dos dois lados)
	// entregue no webhook "recording" (videoUrl) e no Chatwoot (nota privada; acima
	// do limite de anexo vai como link). Desligado por padrão: pesa em disco.
	RecordVideo bool `json:"record_video"`
	// RecordVideoFormat: contact (padrão — vídeo do contato + áudio, sem
	// recodificar) | separate (um MP4 por lado) | side_by_side (os dois lado a
	// lado; recodifica, pesa no CPU).
	RecordVideoFormat string `json:"record_video_format,omitempty"`
	// ImportHistory: ao (re)conectar a conta, importa para o Chatwoot o histórico de
	// conversas 1:1 que o WhatsApp envia (HistorySync). As mensagens entram como NOTA
	// PRIVADA, com a data original, reconstruindo a timeline sem reenviar nada ao
	// contato. Só há HistorySync ao PAREAR o dispositivo — ligue antes de conectar.
	// ImportHistoryDays limita a janela (0 = importHistoryDefaultDays).
	ImportHistory     bool `json:"import_history"`
	ImportHistoryDays int  `json:"import_history_days"`
}

// Limites da importação de histórico (evitam afogar a inbox do Chatwoot).
const (
	importHistoryDefaultDays = 30
	importHistoryMaxDays     = 365
	importHistoryMaxPerChat  = 500
)

func (c ChatwootConfig) valid() bool {
	return c.URL != "" && c.AccountID != 0 && c.AccountToken != "" && c.InboxID != 0
}

// chatwootHost normaliza a origem/URL de um Chatwoot para comparação ("host[:porta]"
// minúsculo). Vazio se não der para extrair.
func chatwootHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}

func (c ChatwootConfig) base() string {
	return strings.TrimRight(c.URL, "/") + "/api/v1/accounts/" + strconv.Itoa(c.AccountID)
}

var cwHTTP = &http.Client{Timeout: 30 * time.Second}

// cwReq faz uma chamada JSON na Application API do Chatwoot.
func (c ChatwootConfig) req(method, path string, body any) (map[string]any, int, error) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base()+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("api-access-token", c.AccountToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := cwHTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out, resp.StatusCode, nil
}

// ---------- WhatsApp -> Chatwoot (entrada) ----------

// resolvedPhone devolve o telefone real (PN) e resolved=true quando ele foi de
// fato apurado. Para um LID sem PN conhecido no store devolve ("", false) — NÃO
// devolve o número cru do LID, que não é um telefone e não pode virar
// phone_number de contato no Chatwoot.
func (s *Session) resolvedPhone(jid types.JID) (string, bool) {
	if jid.User == "" {
		return "", false
	}
	if jid.Server == types.DefaultUserServer {
		return jid.User, true
	}
	if pn, err := s.client.Store.LIDs.GetPNForLID(context.Background(), jid); err == nil && pn.User != "" {
		return pn.User, true
	}
	return "", false
}

// realPhone devolve o telefone real (PN). Se o JID for um LID não resolvível,
// cai no próprio user (usado só para EXIBIÇÃO — widget/label; nunca para gravar
// phone_number). Para chavear contato no Chatwoot use resolvedPhone/directIdentity.
func (s *Session) realPhone(jid types.JID) string {
	if p, ok := s.resolvedPhone(jid); ok {
		return p
	}
	return jid.User
}

// directIdentity resolve, para uma conversa 1:1, a identidade do contato no
// Chatwoot: o telefone real (PN), o identifier principal, um identifier
// alternativo (o JID @lid, para reencontrar um contato criado antes de o número
// resolver) e se o telefone foi de fato apurado. Quando não foi (LID sem PN),
// resolved=false e o contato é chaveado pelo próprio JID @lid, SEM telefone falso.
func (s *Session) directIdentity(chat, alt types.JID) (phone, chatID, altID string, resolved bool) {
	if chat.Server == types.DefaultUserServer {
		return chat.User, chat.User + "@" + types.DefaultUserServer, "", true
	}
	// chat é @lid: guarda o JID como identifier alternativo p/ backfill posterior.
	altID = chat.String()
	if alt.Server == types.DefaultUserServer && alt.User != "" {
		return alt.User, alt.User + "@" + types.DefaultUserServer, altID, true
	}
	if p, ok := s.resolvedPhone(chat); ok {
		return p, p + "@" + types.DefaultUserServer, altID, true
	}
	// não resolvido: chaveia pelo próprio LID, sem telefone.
	return "", chat.String(), "", false
}

// resolvePeer converte o JID cru do peer de uma chamada (que costuma vir como
// LID) no telefone real (PN) e, quando o contato é conhecido, no nome — para a
// UI/widget mostrarem algo legível em vez de "123@lid" (issue #9).
// callPeerOut devolve o identificador do peer que PODE sair em eventos/records de
// chamada (SSE incoming/call): o telefone real (PN) quando resolvível, ou VAZIO.
// NUNCA o LID cru — o widget/integração faz `phone || peer` e usaria o LID como
// telefone, criando contato lixo (bug 01/10). Com peer vazio vira "desconhecido".
func (s *Session) callPeerOut(peerJidStr string) string {
	jid, err := types.ParseJID(peerJidStr)
	if err != nil {
		return ""
	}
	if p, ok := s.resolvedPhone(jid); ok {
		return p
	}
	return ""
}

func (s *Session) resolvePeer(jidStr string) (phone, name string) {
	jid, err := types.ParseJID(jidStr)
	if err != nil {
		return "", ""
	}
	// SÓ telefone real (PN). Se for um LID não resolvível, phone fica VAZIO — NUNCA
	// os dígitos do LID. Senão o integrador (AstraChat) cria contato com número lixo
	// a partir do evento de ligação (bug reportado 01/10: contatos +63.../+226...).
	// O JID cru segue no campo `peer` do evento p/ a UI exibir algo legível.
	if p, ok := s.resolvedPhone(jid); ok {
		phone = p
	}
	// tenta o nome tanto pelo JID original quanto pelo JID de telefone (os
	// contatos costumam estar indexados pelo PN, não pelo LID).
	lookup := []types.JID{jid}
	if phone != "" {
		lookup = append(lookup, types.NewJID(phone, types.DefaultUserServer))
	}
	for _, j := range lookup {
		ci, err := s.client.Store.Contacts.GetContact(context.Background(), j)
		if err != nil || !ci.Found {
			continue
		}
		switch {
		case ci.FullName != "":
			return phone, ci.FullName
		case ci.PushName != "":
			return phone, ci.PushName
		case ci.BusinessName != "":
			return phone, ci.BusinessName
		}
	}
	return phone, ""
}

// cwSystemContactID identifica o "contato de sistema" do AstraCalls no Chatwoot —
// usado para postar avisos operacionais (ex.: sessão do WhatsApp desconectada).
const cwSystemContactID = "astracalls-system"

// chatwootAlert posta um AVISO do sistema na inbox do Chatwoot como mensagem
// RECEBIDA (bolha à esquerda, não-lida) para chamar a atenção do atendente. É
// usado quando algo operacional precisa de ação humana — hoje, quando a sessão
// do WhatsApp cai e precisa reconectar. Best-effort: falha só loga.
func (s *Session) chatwootAlert(text string) {
	cfg := s.getChatwoot()
	if !cfg.valid() {
		return
	}
	_, convID, err := cfg.ensureTicket(cwSystemContactID, "", "AstraCalls (sistema)", "", false)
	if err != nil {
		s.log.Error("chatwoot: alerta — abrir conversa falhou", "err", err)
		return
	}
	// source_id próprio por aviso: com o mesmo valor em todos, um Chatwoot que
	// deduplica por source_id só mostraria o primeiro.
	if err := cfg.postText(convID, text, cwIncoming, "alert:"+rand.Text(), "", 0, nil); err != nil {
		s.log.Error("chatwoot: alerta — post falhou", "err", err)
	}
}

// shouldMirrorOwn decide se uma mensagem from_me deve ser espelhada no Chatwoot
// como nota privada. Espelha o que a conta enviou por fora do Chatwoot: sempre o
// que sai do APARELHO, e o que sai da nossa API quando mirror_api está ligado. O
// que o agente mandou pelo próprio Chatwoot nunca é espelhado — já está na
// conversa, espelhar duplicaria.
func (s *Session) shouldMirrorOwn(msgID string, cfg ChatwootConfig) bool {
	origin, sent := s.selfSentOrigin(msgID)
	if !sent {
		return true // veio do aparelho
	}
	return origin == selfSentAPI && cfg.MirrorAPI
}

func (s *Session) chatwootPushIncoming(evt *events.Message) {
	cfg := s.getChatwoot()
	if !cfg.valid() {
		return
	}
	// Mensagem interna do protocolo (o celular da própria conta responde a
	// pedido de reenvio, compartilha chaves, avisa sync de histórico): não é
	// conversa. A edição também vem como ProtocolMessage e segue normal.
	if pm := evt.Message.GetProtocolMessage(); pm != nil && pm.GetType() != waE2E.ProtocolMessage_MESSAGE_EDIT {
		return
	}
	if evt.Info.IsFromMe {
		if !s.shouldMirrorOwn(evt.Info.ID, cfg) {
			return
		}
		switch evt.Info.Chat.Server {
		case types.DefaultUserServer, types.HiddenUserServer:
			s.chatwootMirrorOwn(cfg, evt)
		case types.GroupServer:
			if cfg.Groups {
				s.chatwootMirrorOwnGroup(cfg, evt)
			}
		}
		return
	}
	switch evt.Info.Chat.Server {
	case types.GroupServer:
		if cfg.Groups && !cfg.GroupsSkipIncoming {
			s.chatwootPushGroup(cfg, evt)
		}
	case types.NewsletterServer:
		if cfg.Channels {
			s.chatwootPushChannel(cfg, evt)
		}
	case types.DefaultUserServer, types.HiddenUserServer:
		s.chatwootPushDirect(cfg, evt)
	}
}

// mirrorDeviceTitle é o título colado antes de toda mensagem espelhada que a
// conta enviou pelo APARELHO (fora do Chatwoot), para o atendente identificar a
// origem na nota privada.
const mirrorDeviceTitle = "📲 Enviado pelo aparelho:\n"

// mirrorAPITitle: título da nota privada do que foi enviado pela API (mirror_api).
const mirrorAPITitle = "🤖 Enviado pela API:\n"

// chatwootMirrorAPI espelha, como NOTA PRIVADA, uma mensagem que ESTE servidor
// enviou pela API, quando o toggle mirror_api está ligado. O WhatsApp não devolve
// eco do que o próprio aparelho vinculado envia (só do celular/outros aparelhos),
// então o espelhamento acontece aqui, no momento do envio.
func (s *Session) chatwootMirrorAPI(chat types.JID, msgID string, ts int64, msg *waE2E.Message) {
	cfg := s.getChatwoot()
	if !cfg.valid() || !cfg.MirrorAPI || msg == nil {
		return
	}
	if pm := msg.GetProtocolMessage(); pm != nil {
		return // reação/edição/revogação não vira nota
	}
	if msg.GetReactionMessage() != nil {
		return
	}
	// botões/lista/interativos não têm texto "plano": a nota leva um resumo
	if messageText(msg) == "" && downloadableOf(msg) == nil {
		sum := interactiveSummary(msg)
		if sum == "" {
			return
		}
		msg = &waE2E.Message{Conversation: proto.String(sum)}
	}
	info := types.MessageInfo{ID: msgID, Timestamp: time.UnixMilli(ts)}
	info.Chat = chat
	info.IsFromMe = true
	if id := s.client.Store.ID; id != nil {
		info.Sender = id.ToNonAD()
	}
	info.IsGroup = chat.Server == types.GroupServer
	evt := &events.Message{Info: info, Message: msg}
	switch chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer:
		s.chatwootMirrorOwnTitled(cfg, evt, mirrorAPITitle)
	case types.GroupServer:
		if cfg.Groups {
			s.chatwootMirrorOwnGroupTitled(cfg, evt, mirrorAPITitle)
		}
	}
}

// chatwootMirrorOwn espelha, como NOTA PRIVADA, uma mensagem 1:1 que a conta
// enviou pelo aparelho — para o agente ver no Chatwoot o que foi dito por fora.
// Não é reenviado ao contato (nota privada não dispara o webhook de saída).
func (s *Session) chatwootMirrorOwn(cfg ChatwootConfig, evt *events.Message) {
	s.chatwootMirrorOwnTitled(cfg, evt, mirrorDeviceTitle)
}

func (s *Session) chatwootMirrorOwnTitled(cfg ChatwootConfig, evt *events.Message, title string) {
	chat := evt.Info.Chat // numa msg from_me 1:1, o Chat é o destinatário
	phone, chatID, altID, _ := s.directIdentity(chat, evt.Info.RecipientAlt)
	name := phone
	if name == "" {
		name = chat.User
	}
	avatar := s.cachedAvatar(chat)
	j := deliverContent(evt, title, true)
	j.ChatID = chatID
	j.Phone = phone
	j.AltID = altID
	j.Name = name
	j.Avatar = avatar
	s.chatwootSend(cfg, j)
}

// chatwootPushDirect trata a conversa 1:1 (comportamento original).
func (s *Session) chatwootPushDirect(cfg ChatwootConfig, evt *events.Message) {
	// telefone real (PN), nunca o LID cru
	chat := evt.Info.Chat
	phone, chatID, altID, _ := s.directIdentity(chat, evt.Info.SenderAlt)
	name := evt.Info.PushName
	if name == "" {
		name = phone
		if name == "" {
			name = chat.User
		}
	}
	avatar := s.cachedAvatar(evt.Info.Chat)
	j := deliverContent(evt, "", false)
	j.ChatID = chatID
	j.Phone = phone
	j.AltID = altID
	j.Name = name
	j.Avatar = avatar
	// origem de anúncio (Click to WhatsApp): registra como nota privada p/ o
	// atendente saber de qual campanha o contato veio.
	j.Referral = messageReferral(evt.Message)
	s.chatwootSend(cfg, j)
}

// chatwootPushGroup abre/atualiza uma conversa no Chatwoot para um GRUPO. O
// "contato" é o próprio grupo (identificado pelo JID @g.us) e cada mensagem é
// prefixada com o nome/telefone de quem escreveu, já que a inbox tem 1 contato
// por conversa.
func (s *Session) chatwootPushGroup(cfg ChatwootConfig, evt *events.Message) {
	chatID, name, avatar := s.groupJobTarget(evt.Info.Chat)
	author := evt.Info.PushName
	if author == "" {
		author = s.realPhone(evt.Info.Sender)
	}
	j := deliverContent(evt, "*"+author+"*:\n", false)
	j.ChatID = chatID
	j.Name = name
	j.Avatar = avatar
	j.Attrs = s.groupAuthorAttrs(evt.Info.Sender, evt.Info.SenderAlt, evt.Info.PushName)
	s.chatwootSend(cfg, j)
}

// groupAuthorAttrs monta os content_attributes que identificam QUEM falou numa
// mensagem de grupo (pedido do AstraChat: preencher a lista de participantes em
// tempo real e permitir menção de volta). wa_participant = JID de envio (pode ser
// @lid), wa_participant_phone = telefone real ou "" (nunca os dígitos do LID),
// wa_participant_lid = LID quando conhecido, wa_participant_name = pushName.
func (s *Session) groupAuthorAttrs(sender, alt types.JID, pushName string) map[string]any {
	if sender.IsEmpty() {
		return nil
	}
	phone := ""
	lid := ""
	for _, j := range []types.JID{sender, alt} {
		if j.IsEmpty() {
			continue
		}
		if p, ok := s.resolvedPhone(j); ok && phone == "" {
			phone = p
		}
		if j.Server == types.HiddenUserServer && lid == "" {
			lid = j.ToNonAD().String()
		}
	}
	if lid == "" && sender.Server == types.DefaultUserServer {
		if l, err := s.client.Store.LIDs.GetLIDForPN(context.Background(), sender); err == nil && l.User != "" {
			lid = l.ToNonAD().String()
		}
	}
	return map[string]any{
		"wa_participant":       sender.ToNonAD().String(),
		"wa_participant_phone": phone,
		"wa_participant_lid":   lid,
		"wa_participant_name":  pushName,
	}
}

// chatwootMirrorOwnGroup espelha, como NOTA PRIVADA na conversa do grupo, uma
// mensagem que a conta enviou PELO APARELHO dentro de um grupo — para o agente ver
// no Chatwoot o que o dono da conta falou por fora. Não reenvia nada ao grupo.
func (s *Session) chatwootMirrorOwnGroup(cfg ChatwootConfig, evt *events.Message) {
	s.chatwootMirrorOwnGroupTitled(cfg, evt, mirrorDeviceTitle)
}

func (s *Session) chatwootMirrorOwnGroupTitled(cfg ChatwootConfig, evt *events.Message, title string) {
	chatID, name, avatar := s.groupJobTarget(evt.Info.Chat)
	author := s.client.Store.PushName
	if author == "" {
		author = "Você"
	}
	j := deliverContent(evt, title+"*"+author+" (você)*:\n", true)
	j.ChatID = chatID
	j.Name = name
	j.Avatar = avatar
	if s.client.Store.ID != nil {
		j.Attrs = s.groupAuthorAttrs(s.client.Store.ID.ToNonAD(), s.client.Store.LID.ToNonAD(), author)
	}
	s.chatwootSend(cfg, j)
}

// groupJobTarget resolve a identidade do "contato grupo" no Chatwoot (identifier,
// nome e avatar) a partir do JID do grupo. Só fala com o WhatsApp — nada de
// Chatwoot —, então serve tanto para a entrega imediata quanto para montar o job
// de reentrega.
func (s *Session) groupJobTarget(group types.JID) (chatID, name, avatar string) {
	chatID = group.String() // 1203...@g.us
	name = chatID
	if n := s.cachedGroupName(group); n != "" {
		name = n
	}
	avatar = s.cachedAvatar(group)
	return
}

// groupConversation acha/cria o contato "grupo" (JID @g.us) e sua conversa.
func (s *Session) groupConversation(cfg ChatwootConfig, group types.JID) (int, error) {
	chatID, name, avatar := s.groupJobTarget(group)
	_, convID, err := cfg.ensureTicket(chatID, "", name, avatar, false)
	return convID, err
}

// chatwootPushChannel abre/atualiza uma conversa no Chatwoot para um CANAL
// (newsletter). O contato é o canal; as mensagens vêm do próprio canal, então
// não há prefixo de autor.
func (s *Session) chatwootPushChannel(cfg ChatwootConfig, evt *events.Message) {
	channel := evt.Info.Chat
	chatID := channel.String() // ...@newsletter
	name := chatID
	if n := s.cachedChannelName(channel); n != "" {
		name = n
	}
	j := deliverContent(evt, "", false)
	j.ChatID = chatID
	j.Name = "📢 " + name
	s.chatwootSend(cfg, j)
}

// cwJob é um "recibo" auto-contido de uma entrega ao Chatwoot: carrega tudo que o
// executor precisa para (re)postar a mensagem sem depender de mais nada além do
// cliente do WhatsApp (usado apenas para re-baixar a mídia). É o que persiste na
// fila de reentrega quando o Chatwoot está fora do ar.
type cwJob struct {
	ChatID    string          `json:"chatId"`             // identifier do contato no Chatwoot (telefone@..., JID de grupo/canal)
	Phone     string          `json:"phone"`              // telefone p/ busca do contato (vazio em grupo/canal)
	AltID     string          `json:"altId,omitempty"`    // identifier alternativo (JID @lid) p/ reencontrar contato criado antes do número resolver
	Name      string          `json:"name"`               // nome do contato
	Avatar    string          `json:"avatar"`             // URL do avatar (best-effort)
	Prefix    string          `json:"prefix"`             // prefixo colado antes do texto (autor em grupo, título de espelho)
	Private   bool            `json:"private"`            // nota privada (espelho do que saiu por fora)
	Text      string          `json:"text"`               // texto final já formatado
	SourceID  string          `json:"sourceId"`           // = ID da msg do WhatsApp; idempotência no Chatwoot (dedup na reentrega)
	InReplyTo string          `json:"inReplyTo"`          // ID da msg citada (resposta)
	MsgRaw    json.RawMessage `json:"msg,omitempty"`      // protojson da mensagem; presente só quando há mídia p/ re-baixar
	Referral  map[string]any  `json:"referral,omitempty"` // origem de anúncio (CTWA); vira nota privada p/ o atendente
	Attrs     map[string]any  `json:"attrs,omitempty"`    // content_attributes extras (ex.: wa_participant em grupo)
}

func (j cwJob) hasMedia() bool { return len(j.MsgRaw) > 0 }

// referralIsAd diz se o referral é de anúncio Click to WhatsApp. Só conta sinal
// real de anúncio (ctwa_clid ou sourceType "ad"): link wa.me, busca e link de
// telefone também trazem entryPointSource/ExternalAdReply e não são anúncio.
func referralIsAd(ref map[string]any) bool {
	clid, _ := ref["ctwaClid"].(string)
	st, _ := ref["sourceType"].(string)
	return clid != "" || strings.EqualFold(st, "ad")
}

// referralOriginLabels traduz o entryPointSource das origens que não são anúncio.
var referralOriginLabels = map[string]string{
	"click_to_chat_link":     "link do WhatsApp",
	"phone_number_hyperlink": "link de número de telefone",
	"contact_search":         "busca de contato",
	"global_search_new_chat": "busca do WhatsApp",
}

// formatReferralNote monta a nota privada que avisa o atendente de onde o
// contato veio: anúncio (Click to WhatsApp, com os dados da campanha) ou outra
// origem (link, busca), sem afirmar anúncio. Retorna "" quando não há origem.
func formatReferralNote(ref map[string]any) string {
	if len(ref) == 0 {
		return ""
	}
	var b strings.Builder
	line := func(label, key string) {
		if v, ok := ref[key].(string); ok && v != "" {
			b.WriteString("\n• " + label + ": " + v)
		}
	}
	if !referralIsAd(ref) {
		src, _ := ref["entryPointSource"].(string)
		if src == "" {
			return "" // sem anúncio nem origem conhecida (ex.: prévia de link)
		}
		if label, ok := referralOriginLabels[src]; ok {
			b.WriteString("📍 *Origem: " + label + "*")
		} else {
			b.WriteString("📍 *Origem não identificada* (" + src + ")")
		}
		line("Origem", "utmSource")
		line("Meio", "utmMedium")
		return b.String()
	}
	b.WriteString("📢 *Contato veio de um anúncio (Click to WhatsApp)*")
	line("Título", "title")
	line("Descrição", "body")
	line("Link do anúncio", "sourceUrl")
	line("ID do anúncio", "sourceId")
	line("Click ID (ctwa_clid)", "ctwaClid")
	line("Ref", "ref")
	line("Origem", "utmSource")
	line("Meio", "utmMedium")
	return b.String()
}

// deliverContent monta a parte de CONTEÚDO do job a partir do evento (texto já
// formatado, source_id, citação e, se houver mídia, o proto da mensagem para
// re-download). O chamador completa a identidade do contato (ChatID/Phone/Name/
// Avatar) antes de despachar.
func deliverContent(evt *events.Message, prefix string, private bool) cwJob {
	text := messageText(evt.Message)
	// mensagem EDITADA pelo remetente: como evt.Info.ID == ID original, o Chatwoot
	// deduplicaria e não mostraria nada. Postamos um balão NOVO marcado como
	// editado e ligado ao original via in_reply_to (tratado mais abaixo).
	_, editOrigID, isEdit := unwrapEdit(evt.Message)
	if isEdit {
		prefix = "✏️ _Editada:_\n" + prefix
	}
	// visualização única: sinaliza pro atendente (a mídia baixa e sobe normal)
	if _, viewOnce := unwrapViewOnce(evt.Message); viewOnce {
		text = strings.TrimRight("👁️ _Visualização única_\n"+text, "\n")
	}
	// enquete: anexa o ID da mensagem (p/ referenciar no endpoint de voto)
	if getPoll(evt.Message) != nil && evt.Info.ID != "" {
		text += "\n_PID: " + evt.Info.ID + "_"
	}
	// evento: anexa o ID da mensagem (p/ referenciar no endpoint de RSVP)
	if evt.Message.GetEventMessage() != nil && evt.Info.ID != "" {
		text += "\n_EID: " + evt.Info.ID + "_"
	}
	// mídia num formato que não reconhecemos: avisa o atendente em vez de sumir
	if strings.TrimSpace(text) == "" && unsupportedMedia(evt) {
		text = unsupportedMediaNote
	}
	j := cwJob{Prefix: prefix, Private: private, Text: text, SourceID: evt.Info.ID}
	if isEdit && editOrigID != "" {
		// balão novo (source_id único) que aponta pro original via citação.
		j.SourceID = editOrigID + ":edit:" + strconv.FormatInt(evt.Info.Timestamp.Unix(), 10)
		j.InReplyTo = editOrigID
	} else if ci := messageContextInfo(evt.Message); ci != nil {
		// resposta com citação: in_reply_to = a msg citada
		j.InReplyTo = ci.GetStanzaID()
	}
	// mídia: guarda o proto p/ re-baixar do WhatsApp na hora de postar (a fila fica
	// leve — só metadados, o binário não é persistido).
	if downloadableOf(evt.Message) != nil {
		if raw, err := protojson.Marshal(evt.Message); err == nil {
			j.MsgRaw = raw
		}
	}
	return j
}

// chatwootSend tenta entregar o job imediatamente; se falhar (ex.: Chatwoot fora
// do ar, timeout, 5xx), enfileira para reentrega com backoff em vez de descartar
// a mensagem. É o antídoto para "mensagem recebida enquanto o Chatwoot reiniciava
// se perde".
func (s *Session) chatwootSend(cfg ChatwootConfig, j cwJob) {
	if err := s.execChatwootJob(cfg, j); err != nil {
		s.log.Warn("chatwoot: entrega falhou; enfileirando p/ reentrega", "err", err, "source", j.SourceID)
		s.enqueueChatwoot(j)
	}
}

// execChatwootJob roda a entrega inteira (contato -> conversa -> post). É a
// unidade retryável: qualquer passo que fale com o Chatwoot pode falhar aqui e o
// job volta pra fila. Só re-baixa mídia do WhatsApp quando o job carrega uma.
func (s *Session) execChatwootJob(cfg ChatwootConfig, j cwJob) error {
	// Nada a postar (mensagem de protocolo, tipo sem texto): não abre contato
	// nem conversa — senão o Chatwoot ganha um ticket vazio.
	if strings.TrimSpace(j.Text) == "" && !j.hasMedia() && formatReferralNote(j.Referral) == "" {
		return nil
	}
	// nota privada espelhada (aparelho/API) vai no último ticket, sem abrir outro
	_, convID, err := cfg.ensureTicket(j.ChatID, j.Phone, j.Name, j.Avatar, j.Private, j.AltID)
	if err != nil {
		return err
	}
	// origem de anúncio (CTWA): nota privada avisando de qual campanha o contato
	// veio. Best-effort e dedup por source_id derivado (não repete na reentrega);
	// nunca aborta a entrega da mensagem em si.
	// Só posta quando a origem muda para o contato (ou num ticket novo): o
	// WhatsApp repete o contextInfo de origem em toda mensagem da conversa.
	if note := formatReferralNote(j.Referral); note != "" {
		if ok, release := referralNotes.claim(s.id, j.ChatID, convID, referralKey(j.Referral)); ok {
			if perr := cfg.postText(convID, note, cwPrivate, j.SourceID+":ref", "", 0, nil); perr != nil {
				release()
				s.log.Debug("chatwoot: nota de referral falhou", "err", perr, "source", j.SourceID)
			}
		}
	}
	// mídia: re-baixa do WhatsApp e sobe como anexo. Se o download falhar (mídia
	// expirada, etc.), cai para o texto — mantém o comportamento antigo.
	if j.hasMedia() {
		var msg waE2E.Message
		if uerr := protojson.Unmarshal(j.MsgRaw, &msg); uerr == nil {
			if dl := downloadableOf(&msg); dl != nil {
				data, derr := s.client.Download(context.Background(), dl)
				if derr == nil && len(data) > 0 {
					fname, mime := mediaMeta(&msg)
					if perr := cfg.postAttachment(convID, j.Prefix+j.Text, fname, mime, data, dirFromPrivate(j.Private), j.SourceID, j.InReplyTo, 0, j.Attrs); perr != nil {
						return fmt.Errorf("post attachment: %w", perr)
					}
					return nil
				}
			}
		}
	}
	if strings.TrimSpace(j.Text) == "" {
		return nil
	}
	if err := cfg.postText(convID, j.Prefix+j.Text, dirFromPrivate(j.Private), j.SourceID, j.InReplyTo, 0, j.Attrs); err != nil {
		return fmt.Errorf("post message: %w", err)
	}
	return nil
}

// avatarSynced evita re-sincronizar a foto a cada mensagem (1x por contato/processo).
var avatarSynced sync.Map

// ensureContact acha (por telefone, ou por identifier quando phone == "" no caso
// de grupos/canais) ou cria o contato e garante o source_id da inbox.
func (c ChatwootConfig) ensureContact(chatID, phone, name, avatarURL string, altIDs ...string) (contactID int, sourceID string, err error) {
	// buscas: por telefone (1:1) ou pelo identifier (grupo/canal), e ainda por
	// quaisquer identificadores alternativos (ex.: o JID @lid do contato), para
	// reencontrar um contato criado ANTES de resolvermos o número real e fazer o
	// backfill do telefone nele — em vez de criar um contato duplicado.
	queries := make([]string, 0, 2+len(altIDs))
	if phone != "" {
		queries = append(queries, phone)
		// 9º dígito BR: o contato pode ter sido criado na OUTRA forma (com/sem o 9).
		// A busca do Chatwoot é por substring e não casa as duas, então procuramos
		// também pela variante p/ reencontrar e CANONICALIZAR em vez de duplicar.
		if v := brNinthDigitVariant(phone); v != "" {
			queries = append(queries, v)
		}
	} else {
		queries = append(queries, chatID)
	}
	queries = append(queries, altIDs...)

	seen := map[string]bool{}
	for _, query := range queries {
		if query == "" || seen[query] {
			continue
		}
		seen[query] = true
		res, code, e := c.req(http.MethodGet, "/contacts/search?q="+url.QueryEscape(query), nil)
		if e != nil || code != 200 {
			continue
		}
		for _, it := range asList(res["payload"]) {
			m := asMap(it)
			ident := asStr(m["identifier"])
			attr := ""
			if ca := asMap(m["custom_attributes"]); ca != nil {
				attr = asStr(ca[cwChatIDAttr])
			}
			// Fix (@diegotiemann, PR #11): numa busca 1:1 por telefone, não
			// reutilizar um contato de GRUPO legado ({phone}-{ts}@g.us) que casou
			// pelo número.
			if isGroupChatID(ident) && ident != chatID {
				continue
			}
			if isGroupChatID(attr) && attr != chatID {
				continue
			}
			// grupos/canais (busca por identifier): exige match exato do JID/attr.
			if phone == "" && ident != chatID && attr != chatID {
				continue
			}
			if id := asInt(m["id"]); id != 0 {
				c.syncAvatar(id, avatarURL)
				// Canonicaliza o contato achado numa forma divergente (ex.: cadastrado
				// com o 9º dígito, ou via @lid antes de o PN resolver): phone_number,
				// identifier E wacalls_chat_id → forma canônica, de uma vez. Corrigir só
				// o telefone deixava o contato "meio migrado" (identifier/attr com o 9),
				// e reply/dedup de echo/próximo match podiam divergir de novo. Best-effort.
				needPhone := phone != "" && digitsOnly(asStr(m["phone_number"])) != phone
				needIdent := phone != "" && ident != "" && ident != chatID
				needAttr := phone != "" && attr != "" && attr != chatID
				if needPhone || needIdent || needAttr {
					c.canonicalizeContact(id, chatID, phone, asMap(m["custom_attributes"]))
				}
				if sid := sourceIDForInbox(m, c.InboxID); sid != "" {
					return id, sid, nil
				}
				// achou contato mas sem source_id p/ esta inbox -> cria contact_inbox
				sid, e2 := c.ensureContactInbox(id)
				return id, sid, e2
			}
		}
	}
	// cria contato
	body := map[string]any{
		"inbox_id":   c.InboxID,
		"name":       name,
		"identifier": chatID,
		"custom_attributes": map[string]any{
			cwChatIDAttr: chatID,
		},
	}
	if phone != "" {
		body["phone_number"] = "+" + phone
	}
	if avatarURL != "" {
		body["avatar_url"] = avatarURL
	}
	res, code, e := c.req(http.MethodPost, "/contacts", body)
	if e != nil {
		return 0, "", e
	}
	if code >= 300 {
		return 0, "", fmt.Errorf("create contact http %d", code)
	}
	contact := asMap(asMap(res["payload"])["contact"])
	id := asInt(contact["id"])
	if avatarURL != "" {
		avatarSynced.Store(fmt.Sprintf("%d:%d", c.AccountID, id), true)
	}
	sid := sourceIDForInbox(contact, c.InboxID)
	if sid == "" {
		sid, _ = c.ensureContactInbox(id)
	}
	return id, sid, nil
}

// backfillPhone corrige o phone_number de um contato existente que estava sem
// número (ou com um número errado) — tipicamente um contato criado a partir de um
// @lid antes de o telefone real (PN) resolver. Best-effort: o Chatwoot pode
// recusar (ex.: número já pertence a outro contato); nesse caso não faz nada.
func (c ChatwootConfig) backfillPhone(contactID int, phone string) {
	_, _, _ = c.req(http.MethodPut, fmt.Sprintf("/contacts/%d", contactID), map[string]any{"phone_number": "+" + phone})
}

// canonicalizeContact põe um contato 100% na forma canônica de uma vez: phone_number,
// identifier (<canônico>@s.whatsapp.net = chatID) e o atributo wacalls_chat_id. Mescla
// os custom_attributes existentes (não apaga outros). Best-effort (PUT pode ser recusado).
func (c ChatwootConfig) canonicalizeContact(contactID int, chatID, phone string, existingAttrs map[string]any) {
	attrs := map[string]any{}
	for k, v := range existingAttrs {
		attrs[k] = v
	}
	attrs[cwChatIDAttr] = chatID
	body := map[string]any{
		"identifier":        chatID,
		"custom_attributes": attrs,
	}
	if phone != "" {
		body["phone_number"] = "+" + phone
	}
	_, _, _ = c.req(http.MethodPut, fmt.Sprintf("/contacts/%d", contactID), body)
}

// brNinthDigitVariant devolve a OUTRA forma de um celular BR quanto ao 9º dígito: se
// vier SEM o 9 (55 + DDD + 8 díg.), devolve COM o 9; se vier COM, devolve sem. Vazio
// para telefone fixo, não-BR ou formato inesperado (nunca chuta). Respeita o DDD.
func brNinthDigitVariant(phone string) string {
	d := digitsOnly(phone)
	if !strings.HasPrefix(d, "55") {
		return "" // não-BR
	}
	rest := d[2:] // DDD + assinante
	if len(rest) < 10 || len(rest) > 11 {
		return "" // precisa ser DDD(2) + 8 ou 9 dígitos
	}
	ddd := rest[:2]
	sub := rest[2:]
	if ddd[0] < '1' || ddd[0] > '9' { // DDD válido 11..99
		return ""
	}
	switch len(sub) {
	case 8:
		// sem o 9: só celular (assinante começa em 6-9); fixo (2-5) não tem variante.
		if sub[0] < '6' {
			return ""
		}
		return "55" + ddd + "9" + sub
	case 9:
		// com o 9 na frente: devolve a forma sem o 9.
		if sub[0] != '9' {
			return ""
		}
		return "55" + ddd + sub[1:]
	}
	return ""
}

// syncAvatar atualiza a foto do contato existente (uma vez por processo).
func (c ChatwootConfig) syncAvatar(contactID int, avatarURL string) {
	if avatarURL == "" {
		return
	}
	key := fmt.Sprintf("%d:%d", c.AccountID, contactID)
	if _, done := avatarSynced.LoadOrStore(key, true); done {
		return
	}
	_, _, _ = c.req(http.MethodPut, fmt.Sprintf("/contacts/%d", contactID), map[string]any{"avatar_url": avatarURL})
}

func (c ChatwootConfig) ensureContactInbox(contactID int) (string, error) {
	body := map[string]any{"inbox_id": c.InboxID}
	res, _, e := c.req(http.MethodPost, fmt.Sprintf("/contacts/%d/contact_inboxes", contactID), body)
	if e != nil {
		return "", e
	}
	return asStr(res["source_id"]), nil
}

// ticketLocks serializa "achar ou criar contato e conversa" por contato. Sem isso
// duas mensagens quase simultâneas de um contato novo não encontravam nada e
// criavam, cada uma, o seu contact_inbox e a sua conversa.
var ticketLocks [256]sync.Mutex

func ticketLock(c ChatwootConfig, chatID, phone string) *sync.Mutex {
	who := chatID
	if phone != "" {
		// últimos 8 dígitos: o mesmo número com e sem o 9º dígito usa a mesma trava
		who = digitsOnly(phone)
		if len(who) > 8 {
			who = who[len(who)-8:]
		}
	}
	h := fnv.New32a()
	fmt.Fprintf(h, "%s|%d|%d|%s", c.URL, c.AccountID, c.InboxID, who)
	return &ticketLocks[h.Sum32()%uint32(len(ticketLocks))]
}

// ensureTicket garante contato e conversa, um de cada vez por contato.
// reuseLast: ver ensureConversationOpt.
func (c ChatwootConfig) ensureTicket(chatID, phone, name, avatarURL string, reuseLast bool, altIDs ...string) (contactID, convID int, err error) {
	mu := ticketLock(c, chatID, phone)
	mu.Lock()
	defer mu.Unlock()
	contactID, sourceID, err := c.ensureContact(chatID, phone, name, avatarURL, altIDs...)
	if err != nil {
		return 0, 0, fmt.Errorf("ensure contact: %w", err)
	}
	convID, err = c.ensureConversationOpt(contactID, sourceID, reuseLast)
	if err != nil {
		return contactID, 0, fmt.Errorf("ensure conversation: %w", err)
	}
	return contactID, convID, nil
}

// ensureConversation reutiliza uma conversa aberta da inbox ou cria uma nova.
func (c ChatwootConfig) ensureConversation(contactID int, sourceID string) (int, error) {
	return c.ensureConversationOpt(contactID, sourceID, false)
}

// ensureConversationOpt: com reuseLast (notas privadas espelhadas), sem conversa
// aberta usa o ÚLTIMO ticket do contato na inbox, mesmo resolvido, em vez de abrir
// outro. A nota não reabre o ticket.
func (c ChatwootConfig) ensureConversationOpt(contactID int, sourceID string, reuseLast bool) (int, error) {
	if res, code, e := c.req(http.MethodGet, fmt.Sprintf("/contacts/%d/conversations", contactID), nil); e == nil && code == 200 {
		lastID, lastAt := 0, int64(-1)
		for _, it := range asList(res["payload"]) {
			m := asMap(it)
			if asInt(m["inbox_id"]) == c.InboxID {
				st := asStr(m["status"])
				if st == "open" || st == "pending" || st == "snoozed" {
					return asInt(m["id"]), nil
				}
				at := int64(asInt(m["last_activity_at"]))
				if at == 0 {
					at = int64(asInt(m["created_at"]))
				}
				if id := asInt(m["id"]); at > lastAt || (at == lastAt && id > lastID) {
					lastID, lastAt = id, at
				}
			}
		}
		if reuseLast && lastID > 0 {
			return lastID, nil
		}
	}
	body := map[string]any{
		"source_id": sourceID, "inbox_id": c.InboxID, "contact_id": contactID, "status": "open",
	}
	res, code, e := c.req(http.MethodPost, "/conversations", body)
	if e != nil {
		return 0, e
	}
	if code >= 300 {
		return 0, fmt.Errorf("create conversation http %d", code)
	}
	return asInt(res["id"]), nil
}

// contentAttrs monta o content_attributes do Chatwoot a partir dos campos
// opcionais. external_created_at guarda a data original da mensagem (importação);
// o Chatwoot não a usa para exibir/ordenar — a timeline vem da ORDEM de inserção —
// mas fica como metadado. Devolve nil quando não há nada a anexar.
func contentAttrs(inReplyTo string, createdAt int64, extra map[string]any) map[string]any {
	ca := map[string]any{}
	for k, v := range extra {
		ca[k] = v
	}
	if inReplyTo != "" {
		ca["in_reply_to_external_id"] = inReplyTo
	}
	if createdAt > 0 {
		ca["external_created_at"] = createdAt
	}
	if len(ca) == 0 {
		return nil
	}
	return ca
}

// cwDir é a direção/tipo de uma mensagem postada no Chatwoot.
type cwDir int

const (
	cwIncoming cwDir = iota // recebida (bolha à esquerda). Nunca reenvia.
	cwOutgoing              // enviada (bolha à direita). Reenvio impedido pelo source_id.
	cwPrivate               // nota privada (interna, à direita). Nunca reenvia.
)

// dirFromPrivate converte o antigo bool `private` no cwDir equivalente.
func dirFromPrivate(private bool) cwDir {
	if private {
		return cwPrivate
	}
	return cwIncoming
}

// applyDir grava message_type/private no body JSON conforme a direção.
func (d cwDir) applyDir(body map[string]any) {
	switch d {
	case cwOutgoing:
		body["message_type"] = "outgoing"
	case cwPrivate:
		body["message_type"] = "outgoing"
		body["private"] = true
	default:
		body["message_type"] = "incoming"
	}
}

func (c ChatwootConfig) postText(convID int, content string, dir cwDir, sourceID, inReplyTo string, createdAt int64, extra map[string]any) error {
	body := map[string]any{"content": content, "content_type": "text"}
	dir.applyDir(body)
	if sourceID != "" {
		body["source_id"] = sourceID // = ID da msg do WhatsApp (elo p/ resposta)
	}
	if ca := contentAttrs(inReplyTo, createdAt, extra); ca != nil {
		body["content_attributes"] = ca
	}
	_, code, e := c.req(http.MethodPost, fmt.Sprintf("/conversations/%d/messages", convID), body)
	if e != nil {
		return e
	}
	if code >= 300 {
		return fmt.Errorf("post message http %d", code)
	}
	return nil
}

// postAttachment sobe a mídia como anexo (multipart) numa mensagem incoming.
func (c ChatwootConfig) postAttachment(convID int, content, filename, mime string, data []byte, dir cwDir, sourceID, inReplyTo string, createdAt int64, extra map[string]any) error {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	switch dir {
	case cwOutgoing:
		_ = mw.WriteField("message_type", "outgoing")
	case cwPrivate:
		_ = mw.WriteField("message_type", "outgoing")
		_ = mw.WriteField("private", "true")
	default:
		_ = mw.WriteField("message_type", "incoming")
	}
	if content != "" {
		_ = mw.WriteField("content", content)
	}
	if sourceID != "" {
		_ = mw.WriteField("source_id", sourceID)
	}
	if ca := contentAttrs(inReplyTo, createdAt, extra); ca != nil {
		j, _ := json.Marshal(ca)
		_ = mw.WriteField("content_attributes", string(j))
	}
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name="attachments[]"; filename=%q`, filename)}
	h["Content-Type"] = []string{mime}
	pw, _ := mw.CreatePart(h)
	_, _ = pw.Write(data)
	mw.Close()

	url := c.base() + fmt.Sprintf("/conversations/%d/messages", convID)
	req, err := http.NewRequest(http.MethodPost, url, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("api-access-token", c.AccountToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := cwHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("post attachment http %d", resp.StatusCode)
	}
	return nil
}

// ---------- Chatwoot -> WhatsApp (saída via webhook) ----------

// shouldRelayWebhook decide se um evento de webhook do Chatwoot deve ser
// reenviado ao WhatsApp. Reenvia só mensagens de SAÍDA que o agente escreveu na
// conversa: ignora eventos que não são de criação de mensagem, mensagens de
// entrada, notas privadas, e — crucial — mensagens com source_id, que já existem
// no WhatsApp (echo do aparelho ou histórico importado) e duplicariam se reenviadas.
func shouldRelayWebhook(body map[string]any) bool {
	if asStr(body["event"]) != "message_created" {
		return false
	}
	// "template" = mensagens automáticas do Chatwoot (saudação, fora do horário):
	// também vão ao contato, como no canal oficial (#23).
	if mt := asStr(body["message_type"]); mt != "outgoing" && mt != "template" {
		return false
	}
	if b, ok := body["private"].(bool); ok && b {
		return false
	}
	if asStr(body["source_id"]) != "" {
		return false
	}
	// Mensagem rica (produto/contato/pix/enquete/evento) que o AstraChat já
	// enviou pela API direta (/messages/*) e só criou no timeline p/ o atendente
	// ver. A flag content_attributes.astracall_rich_sent evita o reenvio como
	// texto pelo bridge — senão o cliente receberia duplicado.
	if ca, ok := body["content_attributes"].(map[string]any); ok {
		if v, _ := ca["astracall_rich_sent"].(bool); v {
			return false
		}
	}
	return true
}

func (s *server) handleChatwootWebhook(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payload"})
		return
	}
	// só reenvia ao WhatsApp o que o agente realmente escreveu de novo no Chatwoot
	if !shouldRelayWebhook(body) {
		w.WriteHeader(http.StatusOK)
		return
	}

	chatID := chatIDFromWebhook(body)
	if chatID == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	jid, err := resolveRecipient(chatID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	content := asStr(body["content"])
	attachments := asList(body["attachments"])
	ctx := r.Context()

	// assinatura do atendente: prefixa *Nome*\n no texto e na legenda de mídia.
	// O nome vem do sender do webhook (o agente). Ignora quando não há nome
	// (ex.: automações/bot) pra não sair "undefined".
	sign := func(text string) string { return text }
	if sess.getChatwoot().SignMsg {
		if name := chatwootSenderName(body); name != "" {
			sign = func(text string) string {
				if strings.TrimSpace(text) == "" {
					return text
				}
				return "*" + name + "*\n" + text
			}
		}
	}

	// se o agente respondeu uma mensagem, monta o contexto de citação
	quote := sess.quoteContext(ctx, body)
	// GRUPO: "@5561..." no texto vira menção de verdade (contextInfo.mentionedJid);
	// o corpo do webhook do Chatwoot não tem como informar isso.
	if jid.Server == types.GroupServer {
		// "@todos"/"@all" marca o grupo inteiro
		ms := sess.autoMentions(ctx, jid.String(), content, nil)
		if m := sess.mentionTargets(ctx, ms); len(m) > 0 {
			if quote == nil {
				quote = &waE2E.ContextInfo{}
			}
			quote.MentionedJID = m
		}
		if hasMentionAll(ms) {
			if quote == nil {
				quote = &waE2E.ContextInfo{}
			}
			quote.NonJIDMentions = proto.Uint32(quote.GetNonJIDMentions() | 1)
			content = mentionAllText(content)
		}
	}

	var waMsgID string // ID da 1ª msg do WhatsApp enviada (vira source_id no Chatwoot)
	var sendErr error  // última falha de envio ao WhatsApp (p/ sinalizar ao Chatwoot)
	attempted := false // houve algo pra enviar (texto e/ou anexo)

	// texto (só envia separado se não houver exatamente 1 anexo)
	if strings.TrimSpace(content) != "" && len(attachments) != 1 {
		attempted = true
		signed := sign(content)
		var msg *waE2E.Message
		pctx, pcancel := context.WithTimeout(ctx, linkPreviewTimeout)
		if p := sess.linkPreviewFor(pctx, signed); p != nil {
			// com link: leva título, descrição e foto, como o app faz (linkpreview.go)
			msg = linkPreviewMessage(signed, p, quote)
			sess.linkPreviewUpload(pctx, msg, p)
		}
		pcancel()
		if msg != nil {
			// já montada com a prévia
		} else if quote != nil {
			msg = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String(signed), ContextInfo: quote,
			}}
		} else {
			msg = &waE2E.Message{Conversation: proto.String(signed)}
		}
		if id, e := sess.sendAndMark(ctx, jid, msg); e == nil {
			waMsgID = id
		} else {
			// antes o erro era descartado em silêncio: a mensagem sumia e o Chatwoot
			// achava que entregou (recebia 200). Agora loga e sinaliza mais abaixo.
			sendErr = e
			s.log.Error("chatwoot->wa: envio de texto falhou", "err", e, "chat", chatID)
		}
	}
	// anexos
	for _, it := range attachments {
		a := asMap(it)
		url := asStr(a["data_url"])
		if url == "" {
			continue
		}
		caption := ""
		if len(attachments) == 1 {
			caption = sign(content)
		}
		// Chatwoot já entrega mimetype e nome reais no anexo; sem isso o Android
		// mostra documento como ".bin" (assume application/octet-stream).
		attempted = true
		nameHint := firstNonEmptyOf(asStr(a["file_name"]), asStr(a["filename"]))
		mimeHint := firstNonEmptyOf(asStr(a["content_type"]), asStr(a["mimetype"]))
		id, ferr := sess.sendChatwootFile(ctx, jid, asStr(a["file_type"]), url, caption, nameHint, mimeHint, quote)
		if ferr != nil {
			sendErr = ferr
			s.log.Error("chatwoot->wa: send file failed", "err", ferr)
		} else if waMsgID == "" {
			waMsgID = id
		}
	}
	// grava o source_id na mensagem de SAÍDA do Chatwoot (amarra citação cliente->agente)
	if waMsgID != "" {
		if cwMsgID := asInt(body["id"]); cwMsgID != 0 {
			go sess.setMessageSourceID(cwMsgID, waMsgID)
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if attempted {
		// NADA foi enviado ao WhatsApp (ex.: sessão caída / websocket EOF). NÃO
		// responder 200 — isso fazia o Chatwoot considerar entregue e a mensagem
		// sumia sem retry. Retorna erro pra o Chatwoot re-tentar o webhook e/ou
		// marcar a mensagem como falha (visível ao atendente). Como no sucesso o
		// source_id bloqueia reentrega, aqui (sem envio) não há risco de duplicar.
		errMsg := "envio ao WhatsApp falhou (sessão indisponível?)"
		if sendErr != nil {
			_, body := sendErrorResponse(sendErr)
			errMsg = body["error"]
		}
		s.log.Error("chatwoot->wa: nenhuma mensagem enviada; sinalizando falha ao Chatwoot",
			"chat", chatID, "err", errMsg)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": errMsg, "status": "not_sent"})
		return
	}
	// nada pra enviar (ex.: webhook sem conteúdo relevante): ok silencioso.
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// chatwootSenderName extrai o nome do atendente do webhook de saída. Retorna ""
// quando não há remetente humano (automações/bot sem nome), pra não assinar.
func chatwootSenderName(body map[string]any) string {
	sender := asMap(body["sender"])
	if sender == nil {
		return ""
	}
	// só assina quando o remetente é um usuário/agente (não contato/bot sem nome)
	if t := asStr(sender["type"]); t != "" && t != "user" && t != "agent" {
		return ""
	}
	if n := strings.TrimSpace(asStr(sender["name"])); n != "" {
		return n
	}
	return strings.TrimSpace(asStr(sender["available_name"]))
}

// quoteContext monta o ContextInfo de citação a partir do webhook do Chatwoot.
// Usa in_reply_to_external_id (o ID da msg do WhatsApp que setamos como source_id);
// se vier só in_reply_to (id da msg no Chatwoot), resolve o source_id via API.
func (s *Session) quoteContext(ctx context.Context, body map[string]any) *waE2E.ContextInfo {
	ca := asMap(body["content_attributes"])
	if ca == nil {
		return nil
	}
	extID := asStr(ca["in_reply_to_external_id"])
	if extID == "" {
		if rid := asInt(ca["in_reply_to"]); rid != 0 {
			convID := asInt(asMap(body["conversation"])["id"])
			extID = s.getChatwoot().messageSourceID(convID, rid)
		}
	}
	if extID == "" {
		return nil
	}
	_, senderStr, _, raw, err := s.mgr.store.findMessage(ctx, s.id, extID)
	if err != nil {
		return nil
	}
	ci := &waE2E.ContextInfo{StanzaID: proto.String(extID)}
	if senderStr != "" {
		ci.Participant = proto.String(senderStr)
	}
	if len(raw) > 0 {
		var qm waE2E.Message
		if protojson.Unmarshal(raw, &qm) == nil {
			ci.QuotedMessage = &qm
		}
	}
	return ci
}

// setMessageSourceID grava o ID da msg do WhatsApp como source_id da mensagem de
// SAÍDA no Chatwoot (endpoint custom do dev), p/ amarrar a citação quando o
// cliente responde uma mensagem do agente. Fire-and-forget.
func (s *Session) setMessageSourceID(chatwootMsgID int, sourceID string) {
	cfg := s.getChatwoot()
	if !cfg.valid() {
		return
	}
	_, code, err := cfg.req(http.MethodPost, "/kanban/connections/set_message_source_id", map[string]any{
		"message_id": chatwootMsgID,
		"source_id":  sourceID,
	})
	if err != nil {
		s.log.Warn("chatwoot: set_message_source_id falhou", "err", err)
	} else if code >= 300 {
		s.log.Warn("chatwoot: set_message_source_id http", "code", code)
	}
}

// messageSourceID busca o source_id (ID externo) de uma mensagem do Chatwoot.
func (c ChatwootConfig) messageSourceID(convID, msgID int) string {
	res, code, e := c.req(http.MethodGet, fmt.Sprintf("/conversations/%d/messages", convID), nil)
	if e != nil || code != 200 {
		return ""
	}
	for _, it := range asList(res["payload"]) {
		m := asMap(it)
		if asInt(m["id"]) == msgID {
			return asStr(m["source_id"])
		}
	}
	return ""
}

// sendChatwootFile baixa o anexo do Chatwoot e envia pelo WhatsApp (com citação opcional).
// nameHint/mimeHint vêm do payload do Chatwoot (file_name/content_type); são usados
// no envio de documento para o WhatsApp Android não exibir o arquivo como ".bin".
func (s *Session) sendChatwootFile(ctx context.Context, jid types.JID, fileType, url, caption, nameHint, mimeHint string, quote *waE2E.ContextInfo) (string, error) {
	data, httpCT, err := fetchMediaWithType("", url, false) // data_url do Chatwoot (confiável, pode ser host interno)
	if err != nil {
		return "", err
	}
	filename := firstNonEmptyOf(nameHint, fileNameFromURL(url))
	switch fileType {
	case "image":
		up, e := s.client.Upload(ctx, data, whatsmeow.MediaImage)
		if e != nil {
			return "", e
		}
		return s.sendAndMark(ctx, jid, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(caption), Mimetype: proto.String("image/jpeg"),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			ContextInfo: quote,
		}})
	case "audio":
		ogg, seconds, waveform, terr := transcodeVoice(data)
		if terr != nil {
			ogg = data // fallback: envia o original
		}
		up, e := s.uploadVoiceNote(ctx, ogg)
		if e != nil {
			return "", e
		}
		am := &waE2E.AudioMessage{
			Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(true),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
			FileEncSHA256:     up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			ContextInfo: quote,
		}
		if terr == nil {
			am.Seconds = proto.Uint32(seconds)
			am.Waveform = waveform
		}
		return s.sendAndMark(ctx, jid, &waE2E.Message{AudioMessage: am})
	case "video":
		up, e := s.client.Upload(ctx, data, whatsmeow.MediaVideo)
		if e != nil {
			return "", e
		}
		return s.sendAndMark(ctx, jid, &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String(caption), Mimetype: proto.String("video/mp4"),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			StreamingSidecar:  up.StreamingSidecar,
			MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
			ContextInfo:       quote,
		}})
	default:
		up, e := s.client.Upload(ctx, data, whatsmeow.MediaDocument)
		if e != nil {
			return "", e
		}
		// Resolve mimetype/nome reais: hint do Chatwoot > extensão do arquivo >
		// Content-Type do download > farejamento dos bytes. Garante que o nome
		// carregue a extensão (Android usa isso para exibir o tipo em vez de ".bin").
		mime := resolveDocMime(mimeHint, filename, httpCT, data)
		filename = ensureFileExt(filename, mime)
		// documento COM legenda: repassa o content do Chatwoot como caption, no mesmo
		// tratamento de imagem/vídeo (embrulhado em documentWithCaptionMessage).
		return s.sendAndMark(ctx, jid, documentWithCaption(&waE2E.DocumentMessage{
			FileName: proto.String(filename), Title: proto.String(filename),
			Mimetype: proto.String(mime),
			URL:      &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			ContextInfo: quote,
		}, caption))
	}
}

// transcodeVoice converte um áudio qualquer em OGG/Opus (nota de voz) e calcula
// a duração e o waveform (64 bytes) p/ o WhatsApp mostrar as ondinhas e o tempo.
func transcodeVoice(input []byte) (ogg []byte, seconds uint32, waveform []byte, err error) {
	tmp, err := os.CreateTemp("", "cwaud-*")
	if err != nil {
		return nil, 0, nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(input); err != nil {
		tmp.Close()
		return nil, 0, nil, err
	}
	tmp.Close()

	var oggBuf bytes.Buffer
	c1 := exec.Command("ffmpeg", "-y", "-i", tmp.Name(), "-ac", "1", "-ar", "48000", "-c:a", "libopus", "-b:a", "32k", "-f", "ogg", "pipe:1")
	c1.Stdout = &oggBuf
	if err = c1.Run(); err != nil {
		return nil, 0, nil, err
	}

	var pcmBuf bytes.Buffer
	c2 := exec.Command("ffmpeg", "-y", "-i", tmp.Name(), "-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1")
	c2.Stdout = &pcmBuf
	if err = c2.Run(); err != nil {
		return oggBuf.Bytes(), 0, nil, err
	}
	pcm := pcmBuf.Bytes()
	seconds = uint32(len(pcm) / 2 / 8000)
	return oggBuf.Bytes(), seconds, computeWaveform(pcm), nil
}

func computeWaveform(pcm []byte) []byte {
	const buckets = 64
	out := make([]byte, buckets)
	n := len(pcm) / 2
	if n == 0 {
		return out
	}
	per := n / buckets
	if per < 1 {
		per = 1
	}
	rms := make([]float64, buckets)
	var maxv float64
	for b := 0; b < buckets; b++ {
		start := b * per
		if start >= n {
			break
		}
		end := start + per
		if end > n {
			end = n
		}
		var sum float64
		for i := start; i < end; i++ {
			s := int16(binary.LittleEndian.Uint16(pcm[i*2:]))
			v := float64(s) / 32768.0
			sum += v * v
		}
		r := math.Sqrt(sum / float64(end-start))
		rms[b] = r
		if r > maxv {
			maxv = r
		}
	}
	if maxv > 0 {
		for b := 0; b < buckets; b++ {
			out[b] = byte(rms[b] / maxv * 100)
		}
	}
	return out
}

// extrai o chat id do WhatsApp a partir do payload do webhook do Chatwoot
func chatIDFromWebhook(body map[string]any) string {
	sender := asMap(asMap(asMap(body["conversation"])["meta"])["sender"])
	if ca := asMap(sender["custom_attributes"]); ca != nil {
		if v := asStr(ca[cwChatIDAttr]); v != "" {
			return v
		}
	}
	// Fix (@diegotiemann, PR #11): prioriza o identifier (que guarda o JID de
	// grupo/canal) sobre o phone_number.
	if id := asStr(sender["identifier"]); id != "" {
		return id
	}
	if ph := asStr(sender["phone_number"]); ph != "" {
		return strings.TrimPrefix(ph, "+")
	}
	return ""
}

// handleChatwootResolve: dado account_id + conversation_id, descobre a sessão
// ligada e o telefone do contato (consultando a API do Chatwoot). Usado pelo widget.
func (s *server) handleChatwootResolve(w http.ResponseWriter, r *http.Request) {
	accountID := asInt(r.URL.Query().Get("account_id"))
	convID := r.URL.Query().Get("conversation_id")
	if accountID == 0 || convID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "account_id and conversation_id required"})
		return
	}
	// Host do Chatwoot de onde veio o widget (Origin): separa contas de mesmo número
	// em instalações diferentes de Chatwoot.
	host := s.sessions.chatwootScopeHost(r.Header.Get("Origin"))
	s.log.Info("chatwoot resolve", "account_id", accountID, "conversation_id", convID, "host", host)
	// Qualquer sessão da conta serve só para consultar a conversa (mesmo token de conta).
	probe := s.sessions.sessionForChatwoot(host, accountID, 0)
	if probe == nil {
		s.log.Warn("chatwoot resolve: no session for account", "account_id", accountID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no session linked to this chatwoot account"})
		return
	}
	res, code, err := probe.getChatwoot().req(http.MethodGet, "/conversations/"+convID, nil)
	if err != nil || code >= 300 {
		s.log.Error("chatwoot resolve: lookup failed", "code", code, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "chatwoot lookup failed"})
		return
	}
	// Amarra empresa + caixa: a sessão tem que ser a da inbox desta conversa.
	inboxID := asInt(res["inbox_id"])
	sess := s.sessions.sessionForChatwoot(host, accountID, inboxID)
	if sess == nil {
		s.log.Warn("chatwoot resolve: no session for inbox", "account_id", accountID, "inbox_id", inboxID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no session linked to this inbox", "inbox_id": strconv.Itoa(inboxID)})
		return
	}
	sender := asMap(asMap(res["meta"])["sender"])
	name := asStr(sender["name"])
	phone := ""
	if ca := asMap(sender["custom_attributes"]); ca != nil {
		raw := asStr(ca[cwChatIDAttr])
		// Conversa de GRUPO: não tem telefone, mas o widget pode ligar PRO GRUPO
		// (chamada em grupo). Devolve o JID do grupo e se a função está ligada.
		if raw != "" && isGroupChatID(raw) {
			s.log.Info("chatwoot resolve ok (grupo)", "session", sess.id, "inbox_id", inboxID, "group", raw, "name", name)
			writeJSON(w, http.StatusOK, map[string]any{
				"session_id": sess.id, "inbox_id": inboxID, "phone": "", "name": name,
				"group": true, "group_jid": raw, "group_calls": groupCallsEnabled(),
			})
			return
		}
		if raw != "" {
			if jid, e := types.ParseJID(raw); e == nil {
				phone = sess.realPhone(jid) // converte LID->PN se necessário
			} else {
				phone = digitsOnly(raw)
			}
		}
	}
	if phone == "" {
		phone = digitsOnly(asStr(sender["phone_number"]))
	}
	if phone == "" {
		s.log.Warn("chatwoot resolve: contact has no phone", "conversation_id", convID)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "contact has no phone"})
		return
	}
	s.log.Info("chatwoot resolve ok", "session", sess.id, "inbox_id", inboxID, "phone", phone, "name", name)
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sess.id, "inbox_id": inboxID, "phone": phone, "name": name})
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------- handlers de config ----------

func (s *server) handleSetChatwoot(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	// parte da config atual: o que não vier no payload é preservado (senão salvar
	// pelo painel zeraria flags como groups/sign_msg, que ele não envia).
	cfg := sess.getChatwoot()
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payload"})
		return
	}
	// se o token vier vazio (edição), mantém o atual
	if cfg.AccountToken == "" {
		cfg.AccountToken = sess.getChatwoot().AccountToken
	}
	if !cfg.valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "url, account_id, account_token e inbox_id são obrigatórios"})
		return
	}
	sess.setChatwoot(cfg)
	b, _ := json.Marshal(cfg)
	_ = sess.mgr.store.setChatwoot(r.Context(), sess.id, string(b))
	cfg.AccountToken = "" // não devolve o token (mesma regra do GET)
	writeJSON(w, http.StatusOK, map[string]any{"chatwoot": cfg})
}

func (s *server) handleGetChatwoot(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	cfg := sess.getChatwoot()
	cfg.AccountToken = "" // não devolve o token
	writeJSON(w, http.StatusOK, map[string]any{"chatwoot": cfg, "enabled": sess.getChatwoot().valid()})
}

// handleChatwootOpenGroup cria/garante um contato + conversa no Chatwoot para um
// grupo, sob demanda (sem esperar chegar mensagem). Requer Chatwoot configurado.
func (s *server) handleChatwootOpenGroup(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	cfg := sess.getChatwoot()
	if !cfg.valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "chatwoot não configurado nesta sessão"})
		return
	}
	gid, err := resolveGroupJID(r.PathValue("gid"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	chatID, name, avatar := sess.groupJobTarget(gid)
	s.openChatwootConversation(w, cfg, chatID, name, avatar)
}

// handleChatwootOpenChannel: idem para um canal (newsletter).
func (s *server) handleChatwootOpenChannel(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	cfg := sess.getChatwoot()
	if !cfg.valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "chatwoot não configurado nesta sessão"})
		return
	}
	jid, err := resolveNewsletterJID(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	chatID := jid.String()
	name := chatID
	if ni, e := sess.client.GetNewsletterInfo(r.Context(), jid); e == nil && ni.ThreadMeta.Name.Text != "" {
		name = ni.ThreadMeta.Name.Text
	}
	s.openChatwootConversation(w, cfg, chatID, "📢 "+name, "")
	// Canal aberto no Chatwoot passa a ser sincronizado: posts de canal que a
	// conta só SEGUE não chegam como evento (ver channelsync.go).
	sess.enableChannelSync(jid)
}

// openChatwootConversation garante contato + conversa e devolve os ids.
func (s *server) openChatwootConversation(w http.ResponseWriter, cfg ChatwootConfig, chatID, name, avatar string) {
	contactID, convID, err := cfg.ensureTicket(chatID, "", name, avatar, false)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contactId": contactID, "conversationId": convID, "chatId": chatID})
}

func (s *server) handleDeleteChatwoot(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionByID(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	sess.setChatwoot(ChatwootConfig{})
	_ = sess.mgr.store.setChatwoot(r.Context(), sess.id, "")
	w.WriteHeader(http.StatusNoContent)
}

// ---------- helpers de JSON dinâmico ----------

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asList(v any) []any         { l, _ := v.([]any); return l }
func asStr(v any) string         { s, _ := v.(string); return s }
func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// fileNameFromURL extrai o nome do arquivo do último segmento da URL, sem
// query string nem fragmento (data_url do Chatwoot já traz o nome real).
func fileNameFromURL(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	name := u[strings.LastIndex(u, "/")+1:]
	if dec, err := url.PathUnescape(name); err == nil {
		name = dec
	}
	return name
}

// mimeByFileName deduz o mimetype pela extensão do nome (ex.: .pdf ->
// application/pdf). Devolve "" se não reconhecer.
func mimeByFileName(name string) string {
	ext := filepath.Ext(name)
	if ext == "" {
		return ""
	}
	if t := mime.TypeByExtension(ext); t != "" {
		if i := strings.IndexByte(t, ';'); i >= 0 { // remove "; charset=..."
			t = t[:i]
		}
		return strings.TrimSpace(t)
	}
	return ""
}

// isGenericMime informa se o mimetype é vazio ou o genérico "não sei o que é"
// (application/octet-stream) — casos em que o WhatsApp Android exibe ".bin".
func isGenericMime(m string) bool {
	m = strings.TrimSpace(strings.ToLower(m))
	return m == "" || m == "application/octet-stream"
}

// resolveDocMime escolhe o melhor mimetype real para um documento, tentando em
// ordem: hint do Chatwoot > extensão do nome > Content-Type do download HTTP >
// farejamento dos bytes (http.DetectContentType reconhece %PDF, ZIP, etc.).
// Ignora candidatos genéricos (octet-stream) para não deixar o arquivo virar
// ".bin" no celular do destinatário. Só cai no genérico se nada mais servir.
func resolveDocMime(mimeHint, filename, httpCT string, data []byte) string {
	strip := func(m string) string {
		if i := strings.IndexByte(m, ';'); i >= 0 {
			m = m[:i]
		}
		return strings.TrimSpace(m)
	}
	candidates := []string{
		strip(mimeHint),
		mimeByFileName(filename),
		strip(httpCT),
	}
	if len(data) > 0 {
		candidates = append(candidates, strip(http.DetectContentType(data)))
	}
	for _, c := range candidates {
		if !isGenericMime(c) {
			return c
		}
	}
	return "application/octet-stream"
}

// ensureFileExt garante que o nome tenha extensão; se faltar, deriva do mimetype
// (o WhatsApp Android usa a extensão do nome para exibir o tipo do documento).
func ensureFileExt(name, mimeType string) string {
	if name == "" {
		name = "arquivo"
	}
	if filepath.Ext(name) != "" {
		return name
	}
	if i := strings.IndexByte(mimeType, ';'); i >= 0 {
		mimeType = mimeType[:i]
	}
	if exts, _ := mime.ExtensionsByType(strings.TrimSpace(mimeType)); len(exts) > 0 {
		return name + exts[0]
	}
	return name
}

// downloadableOf devolve a parte de mídia da mensagem (ou nil se for texto).
func downloadableOf(m *waE2E.Message) whatsmeow.DownloadableMessage {
	m, _ = unwrapViewOnce(m)
	m = unwrapDocCaption(m)
	m = unwrapBotForwarded(m)
	switch {
	case m.GetImageMessage() != nil:
		return m.GetImageMessage()
	case m.GetAudioMessage() != nil:
		return m.GetAudioMessage()
	case m.GetVideoMessage() != nil:
		return m.GetVideoMessage()
	case m.GetDocumentMessage() != nil:
		return m.GetDocumentMessage()
	case m.GetStickerMessage() != nil:
		return m.GetStickerMessage()
	case m.GetProductMessage() != nil:
		// a imagem do produto/catálogo vira anexo no Chatwoot
		if img := productImage(m.GetProductMessage()); img != nil {
			return img
		}
	}
	return nil
}

// mediaMeta devolve (filename, mimetype) p/ a mídia recebida.
func mediaMeta(m *waE2E.Message) (string, string) {
	m, _ = unwrapViewOnce(m)
	m = unwrapDocCaption(m)
	m = unwrapBotForwarded(m)
	switch {
	case m.GetImageMessage() != nil:
		return "image.jpg", firstNonEmpty(m.GetImageMessage().GetMimetype(), "image/jpeg")
	case m.GetAudioMessage() != nil:
		return "audio.ogg", firstNonEmpty(m.GetAudioMessage().GetMimetype(), "audio/ogg")
	case m.GetVideoMessage() != nil:
		return "video.mp4", firstNonEmpty(m.GetVideoMessage().GetMimetype(), "video/mp4")
	case m.GetDocumentMessage() != nil:
		d := m.GetDocumentMessage()
		return firstNonEmpty(d.GetFileName(), "file"), firstNonEmpty(d.GetMimetype(), "application/octet-stream")
	case m.GetStickerMessage() != nil:
		return "sticker.webp", firstNonEmpty(m.GetStickerMessage().GetMimetype(), "image/webp")
	case m.GetProductMessage() != nil:
		if img := productImage(m.GetProductMessage()); img != nil {
			return "produto.jpg", firstNonEmpty(img.GetMimetype(), "image/jpeg")
		}
	}
	return "file", "application/octet-stream"
}

func sourceIDForInbox(contact map[string]any, inboxID int) string {
	for _, ci := range asList(contact["contact_inboxes"]) {
		m := asMap(ci)
		if asInt(asMap(m["inbox"])["id"]) == inboxID {
			return asStr(m["source_id"])
		}
	}
	return ""
}

// interactiveSummary resume para a nota privada as mensagens interativas que a
// API envia (botões, lista, interactive/native flow), que não têm texto plano.
func interactiveSummary(m *waE2E.Message) string {
	if m == nil {
		return ""
	}
	if inner := m.GetDocumentWithCaptionMessage().GetMessage(); inner != nil {
		return interactiveSummary(inner)
	}
	if inner := m.GetViewOnceMessage().GetMessage(); inner != nil {
		return interactiveSummary(inner)
	}
	if inner := m.GetViewOnceMessageV2().GetMessage(); inner != nil {
		return interactiveSummary(inner)
	}
	var b strings.Builder
	line := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(v)
		}
	}
	switch {
	case m.GetButtonsMessage() != nil:
		bm := m.GetButtonsMessage()
		line(bm.GetContentText())
		line(bm.GetFooterText())
		for _, bt := range bm.GetButtons() {
			line("🔘 " + bt.GetButtonText().GetDisplayText())
		}
	case m.GetListMessage() != nil:
		lm := m.GetListMessage()
		line(lm.GetTitle())
		line(lm.GetDescription())
		line(lm.GetFooterText())
		if bt := lm.GetButtonText(); bt != "" {
			line("📋 " + bt)
		}
		for _, sec := range lm.GetSections() {
			if sec.GetTitle() != "" {
				line("*" + sec.GetTitle() + "*")
			}
			for _, r := range sec.GetRows() {
				line("• " + r.GetTitle())
			}
		}
	case m.GetInteractiveMessage() != nil:
		im := m.GetInteractiveMessage()
		line(im.GetHeader().GetTitle())
		line(im.GetBody().GetText())
		line(im.GetFooter().GetText())
		for _, bt := range im.GetNativeFlowMessage().GetButtons() {
			var p struct {
				DisplayText string `json:"display_text"`
				Title       string `json:"title"`
			}
			_ = json.Unmarshal([]byte(bt.GetButtonParamsJSON()), &p)
			if p.DisplayText != "" {
				line("🔘 " + p.DisplayText)
			} else if p.Title != "" {
				line("📋 " + p.Title)
			}
		}
		for _, c := range im.GetCarouselMessage().GetCards() {
			line("🃏 " + strings.TrimSpace(c.GetHeader().GetTitle()+" "+c.GetBody().GetText()))
		}
	case m.GetTemplateMessage() != nil:
		line(m.GetTemplateMessage().GetHydratedTemplate().GetHydratedContentText())
	}
	return b.String()
}

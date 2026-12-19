package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// messageIDFromRequest lê um id de mensagem fornecido pelo cliente para
// IDEMPOTÊNCIA no envio: header X-Message-ID ou query ?id=. Reenviar com o mesmo
// id não duplica a mensagem no WhatsApp (mesmo id = mesma mensagem). Vazio = o
// whatsmeow gera um id aleatório (comportamento antigo). Pegue um id novo em
// GET /api/sessions/{sid}/messages/new-message-id.
func messageIDFromRequest(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Message-ID")); id != "" {
		return id
	}
	return strings.TrimSpace(r.URL.Query().Get("id"))
}

// msgTarget resolve o par (chat, remetente) de uma mensagem existente a partir do
// corpo da requisição. Para ações como reação, edição, exclusão e "visto", o
// WhatsApp precisa saber quem enviou a mensagem original:
//   - chat: o JID da conversa (campo "to")
//   - sender: quem mandou a msg. Em conversa direta é o próprio contato (ou nós,
//     se fromMe). Em grupo, é o "participant".
func (s *server) msgTarget(sess *Session, to, participant string, fromMe bool) (chat, sender types.JID, err error) {
	chat, err = resolveRecipient(to)
	if err != nil {
		return
	}
	switch {
	case strings.TrimSpace(participant) != "":
		sender, err = types.ParseJID(participant)
	case fromMe && sess.client.Store.ID != nil:
		sender = sess.client.Store.ID.ToNonAD()
	default:
		sender = chat
	}
	return
}

// POST /api/sessions/{sid}/messages/location  {to, latitude, longitude, name?, address?}
func (s *server) handleSendLocation(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To        string  `json:"to"`
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Name      string  `json:"name"`
		Address   string  `json:"address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	s.send(sess, w, r, b.To, &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
		DegreesLatitude:  proto.Float64(b.Latitude),
		DegreesLongitude: proto.Float64(b.Longitude),
		Name:             proto.String(b.Name),
		Address:          proto.String(b.Address),
	}})
}

// POST /api/sessions/{sid}/messages/contact  {to, contacts:[{fullName, phone, vcard?}]}
func (s *server) handleSendContact(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To       string `json:"to"`
		Contacts []struct {
			FullName string `json:"fullName"`
			Phone    string `json:"phone"`
			Vcard    string `json:"vcard"`
		} `json:"contacts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || len(b.Contacts) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "contacts required"})
		return
	}
	build := func(name, phone, vcard string) *waE2E.ContactMessage {
		if strings.TrimSpace(vcard) == "" {
			vcard = "BEGIN:VCARD\nVERSION:3.0\nFN:" + name +
				"\nTEL;type=CELL;waid=" + normalizePhone(phone) + ":" + phone + "\nEND:VCARD"
		}
		return &waE2E.ContactMessage{DisplayName: proto.String(name), Vcard: proto.String(vcard)}
	}
	// Um contato → ContactMessage; vários → ContactsArrayMessage.
	if len(b.Contacts) == 1 {
		c := b.Contacts[0]
		s.send(sess, w, r, b.To, &waE2E.Message{ContactMessage: build(c.FullName, c.Phone, c.Vcard)})
		return
	}
	arr := make([]*waE2E.ContactMessage, 0, len(b.Contacts))
	for _, c := range b.Contacts {
		arr = append(arr, build(c.FullName, c.Phone, c.Vcard))
	}
	s.send(sess, w, r, b.To, &waE2E.Message{ContactsArrayMessage: &waE2E.ContactsArrayMessage{Contacts: arr}})
}

// POST /api/sessions/{sid}/messages/poll  {to, name, options:[...], multipleAnswers?}
func (s *server) handleSendPoll(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To              string   `json:"to"`
		Name            string   `json:"name"`
		Options         []string `json:"options"`
		MultipleAnswers bool     `json:"multipleAnswers"`
		// o contato pode sugerir uma opção nova na enquete
		AllowAddOption bool `json:"allowAddOption"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || strings.TrimSpace(b.Name) == "" || len(b.Options) < 2 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name and at least 2 options required"})
		return
	}
	selectable := 1
	if b.MultipleAnswers {
		selectable = 0 // 0 = múltipla escolha sem limite
	}
	poll := sess.client.BuildPollCreation(b.Name, b.Options, selectable)
	if b.AllowAddOption && poll.GetPollCreationMessage() != nil {
		poll.PollCreationMessage.AllowAddOption = proto.Bool(true)
	}
	s.send(sess, w, r, b.To, poll)
}

// POST /api/sessions/{sid}/messages/link-preview  {to, url?, text?, title?, description?, image?}
// Busca título, descrição e foto da página (o que vier no corpo tem prioridade) e
// manda a foto grande, como o app. url vazio usa o primeiro link do texto.
func (s *server) handleSendLinkPreview(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To, URL, Text, Title, Description, Image string
		QuotedMessageID                          string   `json:"quotedMessageId"`
		Participant                              string   `json:"participant"`
		FromMe                                   bool     `json:"fromMe"`
		Mentions                                 []string `json:"mentions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if strings.TrimSpace(b.URL) == "" {
		b.URL = firstURL(b.Text)
	}
	if strings.TrimSpace(b.URL) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "url required"})
		return
	}
	text := b.Text
	if text == "" {
		text = b.URL
	} else if !strings.Contains(text, b.URL) {
		text += "\n" + b.URL // o WhatsApp só liga a prévia a um link presente no texto
	}
	ctx, cancel := context.WithTimeout(r.Context(), linkPreviewAPITime)
	defer cancel()
	p := sess.fetchPreviewLogged(ctx, b.URL, "api")
	if p == nil {
		p = &linkPreview{URL: b.URL}
	}
	if b.Title != "" {
		p.Title = b.Title
	}
	if b.Description != "" {
		p.Description = b.Description
	}
	if b.Image != "" {
		p.Thumbnail, p.Image = nil, nil
		p.loadImage(ctx, linkPreviewHTTP, nil, b.Image)
	}
	var msg *waE2E.Message
	if p.Title == "" && len(p.Thumbnail) == 0 {
		msg = &waE2E.Message{Conversation: proto.String(text)} // página sem dados: segue como texto
	} else {
		msg = linkPreviewMessage(text, p, nil)
		sess.linkPreviewUpload(ctx, msg, p)
	}
	applyContextInfo(msg, sess.buildSendContext(r.Context(), b.QuotedMessageID, b.Participant, b.FromMe, sess.autoMentions(r.Context(), b.To, text, b.Mentions)))
	s.send(sess, w, r, b.To, msg)
}

// PUT /api/sessions/{sid}/messages/react  {to, messageId, reaction, participant?, fromMe?}
func (s *server) handleReact(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To, MessageID, Reaction, Participant string
		FromMe                               bool
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.MessageID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId required"})
		return
	}
	chat, sender, err := s.msgTarget(sess, b.To, b.Participant, b.FromMe)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	msg := sess.client.BuildReaction(chat, sender, b.MessageID, b.Reaction)
	s.sendTo(sess, w, r, chat, msg)
}

// PUT /api/sessions/{sid}/messages/edit  {to, messageId, text}
func (s *server) handleEditMessage(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct{ To, MessageID, Text string }
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.MessageID == "" || strings.TrimSpace(b.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId and text required"})
		return
	}
	chat, err := resolveRecipient(b.To)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	newMsg := &waE2E.Message{Conversation: proto.String(b.Text)}
	s.sendTo(sess, w, r, chat, sess.client.BuildEdit(chat, b.MessageID, newMsg))
}

// DELETE /api/sessions/{sid}/messages  {to, messageId, participant?, fromMe?}  (revoke)
func (s *server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To, MessageID, Participant string
		FromMe                     bool
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.MessageID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId required"})
		return
	}
	chat, sender, err := s.msgTarget(sess, b.To, b.Participant, b.FromMe)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.sendTo(sess, w, r, chat, sess.client.BuildRevoke(chat, sender, b.MessageID))
}

// POST /api/sessions/{sid}/messages/seen  {to, messageId?, messageIds?, participant?}
func (s *server) handleMarkSeen(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To          string   `json:"to"`
		MessageID   string   `json:"messageId"`
		MessageIDs  []string `json:"messageIds"`
		Participant string   `json:"participant"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	ids := b.MessageIDs
	if b.MessageID != "" {
		ids = append(ids, b.MessageID)
	}
	if len(ids) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "messageId(s) required"})
		return
	}
	chat, sender, err := s.msgTarget(sess, b.To, b.Participant, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := sess.client.MarkRead(r.Context(), ids, time.Now(), chat, sender); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ids": ids})
}

// POST /api/sessions/{sid}/messages/typing  {to, typing:true|false, audio?:bool}
func (s *server) handleTyping(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To     string `json:"to"`
		Typing bool   `json:"typing"`
		Audio  bool   `json:"audio"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	chat, err := resolveRecipient(b.To)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	state := types.ChatPresencePaused
	if b.Typing {
		state = types.ChatPresenceComposing
	}
	media := types.ChatPresenceMediaText
	if b.Audio {
		media = types.ChatPresenceMediaAudio
	}
	if err := sess.client.SendChatPresence(r.Context(), chat, state, media); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSendEvent cria/envia um EVENTO (EventMessage) do WhatsApp. Espelha o
// padrão dos demais envios ricos. Se a conta/WhatsApp não suportar EventMessage,
// o SendMessage retorna erro e ele é devolvido claro pela resposta.
func (s *server) handleSendEvent(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To          string `json:"to"`
		Name        string `json:"name"`
		Description string `json:"description"`
		StartTime   int64  `json:"startTime"` // epoch (segundos) do início
		EndTime     int64  `json:"endTime"`   // opcional
		Location    string `json:"location"`  // opcional (nome/endereço)
		JoinLink    string `json:"joinLink"`  // opcional (link da call)
		IsCanceled  bool   `json:"isCanceled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || strings.TrimSpace(b.Name) == "" || b.StartTime <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name and startTime (epoch seconds) required"})
		return
	}
	ev := &waE2E.EventMessage{
		Name:      proto.String(strings.TrimSpace(b.Name)),
		StartTime: proto.Int64(b.StartTime),
	}
	if d := strings.TrimSpace(b.Description); d != "" {
		ev.Description = proto.String(d)
	}
	if b.EndTime > 0 {
		ev.EndTime = proto.Int64(b.EndTime)
	}
	if loc := strings.TrimSpace(b.Location); loc != "" {
		ev.Location = &waE2E.LocationMessage{Name: proto.String(loc)}
	}
	if jl := strings.TrimSpace(b.JoinLink); jl != "" {
		ev.JoinLink = proto.String(jl)
	}
	if b.IsCanceled {
		ev.IsCanceled = proto.Bool(true)
	}
	s.send(sess, w, r, b.To, &waE2E.Message{EventMessage: ev})
}

// sendTo despacha uma mensagem já montada para um JID resolvido e devolve o
// mesmo formato de resposta de send().
func (s *server) sendTo(sess *Session, w http.ResponseWriter, r *http.Request, jid types.JID, msg *waE2E.Message) {
	var extra []whatsmeow.SendRequestExtra
	if id := messageIDFromRequest(r); id != "" {
		extra = append(extra, whatsmeow.SendRequestExtra{ID: types.MessageID(id)})
	}
	resp, err := sess.sendResolvingLID(r.Context(), jid, msg, extra...)
	if err != nil {
		code, body := sendErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	sess.recordOutgoing(jid, resp.ID, resp.Timestamp.UnixMilli(), msg)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": resp.ID, "to": jid.String(), "timestamp": resp.Timestamp.UnixMilli(),
	})
}

// sendErrorResponse traduz os erros de envio conhecidos numa resposta limpa:
// número sem WhatsApp (422 not_on_whatsapp) e grupo só de admins (403
// no_permission_in_group). Demais erros seguem como 500 com a mensagem crua.
func sendErrorResponse(err error) (int, map[string]string) {
	switch {
	case errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp):
		return http.StatusUnprocessableEntity, map[string]string{"error": "número sem WhatsApp", "code": "not_on_whatsapp"}
	case errors.Is(err, whatsmeow.ErrNoPermissionInGroup):
		return http.StatusForbidden, map[string]string{"error": "só administradores podem enviar mensagens neste grupo", "code": "no_permission_in_group"}
	}
	return http.StatusInternalServerError, map[string]string{"error": err.Error()}
}

package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// Tipos de mensagem novos (garimpo dez/2026): pedir número, pedir localização,
// álbum, texto de visualização única. Enquete com "adicionar opção" está em
// handleSendPoll (allowAddOption).

// POST /api/sessions/{sid}/messages/request-phone {to}
// Pede ao contato que compartilhe o número de telefone (útil quando ele só
// aparece como LID). O WhatsApp mostra um botão "Compartilhar número".
func (s *server) handleSendRequestPhone(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To string `json:"to"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if strings.TrimSpace(b.To) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to obrigatório"})
		return
	}
	s.send(sess, w, r, b.To, &waE2E.Message{RequestPhoneNumberMessage: &waE2E.RequestPhoneNumberMessage{}})
}

// POST /api/sessions/{sid}/messages/request-location {to, text?}
// Botão "Enviar localização": o contato toca e manda onde está.
func (s *server) handleSendRequestLocation(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To   string `json:"to"`
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if strings.TrimSpace(b.To) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to obrigatório"})
		return
	}
	// o pedido de localização não tem texto próprio: se veio text, ele vai antes
	// como mensagem comum.
	if text := strings.TrimSpace(b.Text); text != "" {
		jid, err := resolveRecipient(b.To)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		tm := &waE2E.Message{Conversation: proto.String(text)}
		if resp, err := sess.sendResolvingLID(r.Context(), jid, tm); err == nil {
			sess.recordOutgoing(jid, resp.ID, resp.Timestamp.UnixMilli(), tm)
		}
	}
	s.send(sess, w, r, b.To, &waE2E.Message{RequestLocationMessage: &waE2E.RequestLocationMessage{}})
}

// POST /api/sessions/{sid}/messages/view-once-text {to, text}
// Texto de visualização única (some depois de lido).
func (s *server) handleSendViewOnceText(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To   string `json:"to"`
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if strings.TrimSpace(b.To) == "" || strings.TrimSpace(b.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to e text obrigatórios"})
		return
	}
	s.send(sess, w, r, b.To, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String(b.Text), ViewOnce: proto.Bool(true),
	}})
}

type albumItem struct {
	Type     string `json:"type"` // image | video (padrão: pelo mimetype/extensão)
	URL      string `json:"url"`
	Base64   string `json:"base64"`
	Caption  string `json:"caption"`
	Mimetype string `json:"mimetype"`
}

// albumItemKind decide imagem ou vídeo.
func albumItemKind(it albumItem) string {
	t := strings.ToLower(strings.TrimSpace(it.Type))
	if t == "image" || t == "video" {
		return t
	}
	m := strings.ToLower(it.Mimetype)
	if strings.HasPrefix(m, "video/") {
		return "video"
	}
	if strings.HasPrefix(m, "image/") {
		return "image"
	}
	u := strings.ToLower(it.URL)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	for _, ext := range []string{".mp4", ".mov", ".m4v", ".3gp", ".webm"} {
		if strings.HasSuffix(u, ext) {
			return "video"
		}
	}
	return "image"
}

// POST /api/sessions/{sid}/messages/album {to, items:[{url|base64, caption?, type?}]}
// Várias fotos/vídeos num bloco só (2 a 30). Envia a mensagem "álbum" e cada
// mídia associada a ela (messageAssociation MEDIA_ALBUM), como o celular faz.
func (s *server) handleSendAlbum(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To    string      `json:"to"`
		Items []albumItem `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || strings.TrimSpace(b.To) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to e items obrigatórios"})
		return
	}
	if len(b.Items) < 2 || len(b.Items) > 30 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "o álbum precisa de 2 a 30 itens"})
		return
	}
	jid, err := resolveRecipient(b.To)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// sobe todas as mídias ANTES de mandar o álbum (falha de mídia não deixa álbum vazio)
	msgs := make([]*waE2E.Message, 0, len(b.Items))
	var nImg, nVid uint32
	for i, it := range b.Items {
		kind := albumItemKind(it)
		mt := whatsmeow.MediaImage
		if kind == "video" {
			mt = whatsmeow.MediaVideo
		}
		data, ferr := fetchMedia(it.Base64, it.URL)
		if ferr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": ferr.Error(), "item": i})
			return
		}
		up, uerr := sess.client.Upload(r.Context(), data, mt)
		if uerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": uerr.Error(), "item": i})
			return
		}
		mime := it.Mimetype
		if kind == "video" {
			nVid++
			if mime == "" {
				mime = "video/mp4"
			}
			msgs = append(msgs, &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				Caption: proto.String(it.Caption), Mimetype: proto.String(mime),
				URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
				FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			}})
		} else {
			nImg++
			if mime == "" {
				mime = "image/jpeg"
			}
			msgs = append(msgs, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				Caption: proto.String(it.Caption), Mimetype: proto.String(mime),
				URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
				FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
			}})
		}
	}
	album := &waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{
		ExpectedImageCount: proto.Uint32(nImg), ExpectedVideoCount: proto.Uint32(nVid),
	}}
	resp, err := sess.sendResolvingLID(r.Context(), jid, album)
	if err != nil {
		code, body := sendErrorResponse(err)
		writeJSON(w, code, body)
		return
	}
	sess.recordOutgoing(jid, resp.ID, resp.Timestamp.UnixMilli(), album)
	ids := make([]types.MessageID, 0, len(msgs))
	var failed []map[string]any
	for i, m := range msgs {
		m.MessageContextInfo = &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{
			AssociationType: waE2E.MessageAssociation_MEDIA_ALBUM.Enum(),
			ParentMessageKey: &waCommon.MessageKey{
				RemoteJID: proto.String(jid.String()), FromMe: proto.Bool(true), ID: proto.String(resp.ID),
			},
		}}
		ir, ierr := sess.sendResolvingLID(r.Context(), jid, m)
		if ierr != nil {
			failed = append(failed, map[string]any{"item": i, "error": ierr.Error()})
			continue
		}
		sess.recordOutgoing(jid, ir.ID, ir.Timestamp.UnixMilli(), m)
		ids = append(ids, ir.ID)
	}
	out := map[string]any{"id": resp.ID, "to": jid.String(), "timestamp": resp.Timestamp.UnixMilli(), "itemIds": ids}
	code := http.StatusOK
	if len(failed) > 0 {
		out["failed"] = failed
		code = http.StatusMultiStatus
	}
	writeJSON(w, code, out)
}

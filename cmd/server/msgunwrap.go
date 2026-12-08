package main

import (
	"sort"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// unwrapAssociatedChild desembrulha associatedChildMessage, que o whatsmeow não
// desembrulha no UnwrapRaw. Foto/vídeo de ÁLBUM e a versão HD/original de uma
// mídia chegam assim; sem isto a mensagem ficava sem texto e sem mídia e era
// descartada em silêncio (webhook vazio, nada no Chatwoot). Retorna o tipo de
// associação (UNKNOWN quando não era filha).
func unwrapAssociatedChild(evt *events.Message) waE2E.MessageAssociation_AssociationType {
	if evt == nil || evt.Message == nil {
		return waE2E.MessageAssociation_UNKNOWN
	}
	outerCI := evt.Message.GetMessageContextInfo()
	inner := evt.Message.GetAssociatedChildMessage().GetMessage()
	if inner == nil {
		return evt.Message.GetMessageContextInfo().GetMessageAssociation().GetAssociationType()
	}
	if inner.MessageContextInfo == nil && outerCI != nil {
		inner.MessageContextInfo = outerCI
	}
	evt.Message = inner
	return inner.GetMessageContextInfo().GetMessageAssociation().GetAssociationType()
}

// isDualUploadCopy: a filha é a cópia HD/original de uma mídia que já chegou
// como mensagem própria (o celular manda as duas). Entregar de novo no Chatwoot
// duplicaria o anexo.
func isDualUploadCopy(t waE2E.MessageAssociation_AssociationType) bool {
	switch t {
	case waE2E.MessageAssociation_HD_IMAGE_DUAL_UPLOAD,
		waE2E.MessageAssociation_HD_VIDEO_DUAL_UPLOAD,
		waE2E.MessageAssociation_HEVC_VIDEO_DUAL_UPLOAD,
		waE2E.MessageAssociation_AV1_VIDEO_DUAL_UPLOAD,
		waE2E.MessageAssociation_STREAMED_HD_VIDEO_DUAL_UPLOAD,
		waE2E.MessageAssociation_ORIGINAL_VIDEO_DUAL_UPLOAD,
		waE2E.MessageAssociation_ORIGINAL_IMAGE_DUAL_UPLOAD:
		return true
	}
	return false
}

// messageFields lista os campos preenchidos do proto (para log de diagnóstico).
func messageFields(m *waE2E.Message) []string {
	if m == nil {
		return nil
	}
	var out []string
	m.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		out = append(out, string(fd.Name()))
		return true
	})
	sort.Strings(out)
	return out
}

// unsupportedMedia: o stanza dizia que era mídia, mas não reconhecemos nenhum
// conteúdo (nem texto nem mídia baixável) — formato novo do WhatsApp.
func unsupportedMedia(evt *events.Message) bool {
	return evt.Info.MediaType != "" && downloadableOf(evt.Message) == nil && messageText(evt.Message) == ""
}

const unsupportedMediaNote = "📎 _Mídia recebida em formato não suportado — veja no celular._"

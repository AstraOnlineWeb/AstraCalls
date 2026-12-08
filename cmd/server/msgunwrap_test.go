package main

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func childEvt(assoc waE2E.MessageAssociation_AssociationType) *events.Message {
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"), DirectPath: proto.String("/x")}}
	return &events.Message{
		Info: types.MessageInfo{ID: "3ACD", MediaType: "image"},
		Message: &waE2E.Message{
			AssociatedChildMessage: &waE2E.FutureProofMessage{Message: img},
			MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{
				AssociationType: assoc.Enum(),
			}},
		},
	}
}

func TestUnwrapAssociatedChildAlbum(t *testing.T) {
	evt := childEvt(waE2E.MessageAssociation_MEDIA_ALBUM)
	if !unsupportedMedia(evt) {
		t.Fatal("antes de desembrulhar a imagem deveria parecer não suportada (era o bug)")
	}
	a := unwrapAssociatedChild(evt)
	if a != waE2E.MessageAssociation_MEDIA_ALBUM {
		t.Fatalf("assoc = %v", a)
	}
	if downloadableOf(evt.Message) == nil {
		t.Fatal("imagem do álbum não ficou baixável")
	}
	if unsupportedMedia(evt) || isDualUploadCopy(a) {
		t.Fatal("foto de álbum deve ser entregue")
	}
	j := deliverContent(evt, "", false)
	if j.MsgRaw == nil {
		t.Fatal("job do Chatwoot sem mídia")
	}
}

func TestUnwrapAssociatedChildHD(t *testing.T) {
	evt := childEvt(waE2E.MessageAssociation_HD_IMAGE_DUAL_UPLOAD)
	if !isDualUploadCopy(unwrapAssociatedChild(evt)) {
		t.Fatal("cópia HD deve ser reconhecida")
	}
}

func TestUnsupportedMediaPlaceholder(t *testing.T) {
	evt := &events.Message{
		Info:    types.MessageInfo{ID: "X", MediaType: "image"},
		Message: &waE2E.Message{QuestionMessage: &waE2E.FutureProofMessage{}},
	}
	unwrapAssociatedChild(evt)
	if !unsupportedMedia(evt) {
		t.Fatal("deveria detectar mídia não suportada")
	}
	if j := deliverContent(evt, "", false); j.Text != unsupportedMediaNote {
		t.Fatalf("texto = %q", j.Text)
	}
	// texto comum não é afetado
	txt := &events.Message{Info: types.MessageInfo{ID: "T"}, Message: &waE2E.Message{Conversation: proto.String("oi")}}
	if unsupportedMedia(txt) {
		t.Fatal("texto não é mídia")
	}
}

package main

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func nlMsg(id int, text string) *types.NewsletterMessage {
	m := &types.NewsletterMessage{
		MessageServerID: types.MessageServerID(id),
		Timestamp:       time.Unix(int64(1_700_000_000+id), 0),
		Type:            "text",
	}
	if text != "" {
		m.Message = &waE2E.Message{Conversation: proto.String(text)}
	}
	return m
}

func serverIDs(ms []*types.NewsletterMessage) []int64 {
	out := make([]int64, 0, len(ms))
	for _, m := range ms {
		out = append(out, int64(m.MessageServerID))
	}
	return out
}

func eqIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNewChannelPostsSoNovosEmOrdem(t *testing.T) {
	// o WhatsApp não garante ordem; nil é ignorado
	msgs := []*types.NewsletterMessage{nlMsg(12, "c"), nlMsg(10, "a"), nil, nlMsg(11, "b"), nlMsg(9, "velho")}
	got := serverIDs(newChannelPosts(msgs, 10, 5))
	if want := []int64{11, 12}; !eqIDs(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNewChannelPostsPrimeiraRodadaLimitaBackfill(t *testing.T) {
	msgs := []*types.NewsletterMessage{nlMsg(1, "a"), nlMsg(2, "b"), nlMsg(3, "c"), nlMsg(4, "d")}
	got := serverIDs(newChannelPosts(msgs, 0, 2))
	if want := []int64{3, 4}; !eqIDs(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := newChannelPosts(msgs, 0, 0); len(got) != 0 {
		t.Fatalf("backfill 0 deveria não trazer nada, veio %v", serverIDs(got))
	}
}

func TestNewChannelPostsNadaNovo(t *testing.T) {
	msgs := []*types.NewsletterMessage{nlMsg(5, "a"), nlMsg(6, "b")}
	if got := newChannelPosts(msgs, 6, 5); len(got) != 0 {
		t.Fatalf("esperava vazio, veio %v", serverIDs(got))
	}
}

func TestChannelPostEventIDEFallback(t *testing.T) {
	ch := types.NewJID("120363401431304374", types.NewsletterServer)
	m := nlMsg(42, "olá")
	m.MessageID = "ABC123"
	evt := channelPostEvent(ch, m)
	if evt.Info.ID != "ABC123" || evt.Info.Chat != ch || messageText(evt.Message) != "olá" {
		t.Fatalf("evento inesperado: %+v", evt.Info)
	}
	m.MessageID = ""
	if id := channelPostEvent(ch, m).Info.ID; id != "nl:120363401431304374:42" {
		t.Fatalf("fallback de id: %q", id)
	}
	if channelPostEvent(ch, m).Info.Chat.Server != types.NewsletterServer {
		t.Fatal("chat deveria ser @newsletter")
	}
}

func TestChannelRoleDelivers(t *testing.T) {
	cases := map[types.NewsletterRole]bool{
		types.NewsletterRoleOwner:      true,
		types.NewsletterRoleAdmin:      true,
		types.NewsletterRoleSubscriber: false,
		"":                             false,
	}
	for role, want := range cases {
		if got := channelRoleDelivers(role); got != want {
			t.Errorf("role %q: got %v, want %v", role, got, want)
		}
	}
}

func TestChannelMessageJSONTrazConteudo(t *testing.T) {
	m := nlMsg(7, "Post do canal")
	m.MessageID = "X1"
	out := channelMessageJSON(m)
	if out["text"] != "Post do canal" || out["id"] != "X1" {
		t.Fatalf("conteúdo faltando: %v", out)
	}
	if _, ok := out["media"]; ok {
		t.Fatalf("texto puro não deveria ter mídia: %v", out)
	}
	img := nlMsg(8, "")
	img.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:  proto.String("legenda"),
		Mimetype: proto.String("image/jpeg"),
		URL:      proto.String("https://mmg.whatsapp.net/x"),
	}}
	out = channelMessageJSON(img)
	if out["text"] != "legenda" {
		t.Fatalf("legenda faltando: %v", out)
	}
	if _, ok := out["media"]; !ok {
		t.Fatalf("imagem deveria ter mídia: %v", out)
	}
	if _, ok := channelMessageJSON(nlMsg(9, ""))["text"]; ok {
		t.Fatal("sem corpo não deveria ter text")
	}
}

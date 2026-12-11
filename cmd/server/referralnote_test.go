package main

import "testing"

func TestReferralNoteOncePerOrigin(t *testing.T) {
	m := &refNoteMemo{last: map[string]string{}}
	search := map[string]any{"entryPointSource": "global_search_new_chat"}
	ad := map[string]any{"sourceType": "ad", "sourceId": "123", "ctwaClid": "abc", "entryPointSource": "ctwa_ad"}
	ad2 := map[string]any{"sourceType": "ad", "sourceId": "999", "ctwaClid": "zzz"}
	post := func(chat string, conv int, ref map[string]any) bool {
		ok, _ := m.claim("s1", chat, conv, referralKey(ref))
		return ok
	}
	// busca repetida = 1 nota
	if !post("c1", 10, search) {
		t.Fatal("1ª mensagem da busca deveria postar")
	}
	for i := 0; i < 4; i++ {
		if post("c1", 10, search) {
			t.Fatal("busca repetida não deveria postar de novo")
		}
	}
	// troca de origem (busca → anúncio) = nova nota; anúncio repetido = 1 nota
	if !post("c1", 10, ad) {
		t.Fatal("troca para anúncio deveria postar")
	}
	if post("c1", 10, ad) {
		t.Fatal("anúncio repetido não deveria postar")
	}
	// outro anúncio = nova nota
	if !post("c1", 10, ad2) {
		t.Fatal("anúncio diferente deveria postar")
	}
	// ticket novo com a mesma origem = nova nota
	if !post("c1", 11, ad2) {
		t.Fatal("ticket novo deveria postar")
	}
	// outro contato é independente
	if !post("c2", 10, search) {
		t.Fatal("outro contato deveria postar")
	}
	// sem origem nunca posta
	if post("c3", 10, map[string]any{"title": "prévia de link"}) || post("c3", 10, nil) {
		t.Fatal("sem origem não deveria postar")
	}
}

func TestReferralNoteReleaseOnFailure(t *testing.T) {
	m := &refNoteMemo{last: map[string]string{}}
	k := referralKey(map[string]any{"entryPointSource": "click_to_chat_link"})
	ok, release := m.claim("s1", "c1", 5, k)
	if !ok {
		t.Fatal("deveria postar")
	}
	release() // post falhou
	if ok, _ := m.claim("s1", "c1", 5, k); !ok {
		t.Fatal("depois de falha deveria tentar de novo")
	}
}

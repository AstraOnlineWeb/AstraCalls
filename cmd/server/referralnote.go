package main

import (
	"strconv"
	"strings"
	"sync"
)

// O WhatsApp repete o contextInfo de origem (entryPointSource, e às vezes o
// externalAdReply do anúncio) em TODA mensagem da conversa iniciada pela busca,
// por link ou por anúncio. A nota "📍 Origem…"/"📢 anúncio" só deve aparecer
// quando a origem muda para aquele contato, ou num ticket novo, e não a cada
// mensagem. A memória fica em RAM: depois de um restart a nota pode sair uma
// vez a mais (inofensivo).

const refMemoMax = 20000

type refNoteMemo struct {
	mu   sync.Mutex
	last map[string]string // sessão|chat -> conversa|origem já avisada
}

var referralNotes = &refNoteMemo{last: map[string]string{}}

// referralKey identifica a origem: anúncio por (sourceId, ctwaClid); outra
// origem por entryPointSource + UTM. "" = sem origem.
func referralKey(ref map[string]any) string {
	if len(ref) == 0 {
		return ""
	}
	g := func(k string) string { v, _ := ref[k].(string); return v }
	if referralIsAd(ref) {
		return "ad|" + g("sourceId") + "|" + g("ctwaClid")
	}
	if g("entryPointSource") == "" {
		return ""
	}
	return "ep|" + strings.Join([]string{g("entryPointSource"), g("utmSource"), g("utmMedium")}, "|")
}

// claim diz se a nota deve ser postada agora e já a marca como avisada.
// Se o post falhar, o chamador chama release para tentar de novo.
func (m *refNoteMemo) claim(sess, chat string, convID int, key string) (ok bool, release func()) {
	if key == "" {
		return false, func() {}
	}
	id := sess + "|" + chat
	val := strconv.Itoa(convID) + "|" + key
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, had := m.last[id]
	if had && prev == val {
		return false, func() {}
	}
	if len(m.last) >= refMemoMax {
		m.last = map[string]string{}
	}
	m.last[id] = val
	return true, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.last[id] == val {
			if had {
				m.last[id] = prev
			} else {
				delete(m.last, id)
			}
		}
	}
}

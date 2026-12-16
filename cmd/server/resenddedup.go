package main

import (
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types/events"
)

// Com o pedido de reenvio ao celular ligado (phoneResendEnabled), a mesma
// mensagem pode chegar por dois caminhos: o remetente reenvia sozinho (retry do
// Signal) e o celular da conta também devolve a cópia dele. Aqui descartamos a
// segunda entrega.
//
// Repetição de ID sozinha NÃO é duplicata: em grupo, um mesmo stanza gera um
// evento só com a chave (SenderKeyDistribution) e outro com o conteúdo. Por isso
// só conta evento com conteúdo, e só descarta quando uma das duas cópias veio do
// celular (UnavailableRequestID preenchido).

const deliveredTTL = 24 * time.Hour // o celular pode estar offline e responder bem depois

type deliveredEntry struct {
	at        time.Time
	fromPhone bool
}

type deliveredMemo struct {
	mu        sync.Mutex
	seen      map[string]deliveredEntry // sessão|id
	lastSweep time.Time
}

var deliveredMessages = &deliveredMemo{seen: map[string]deliveredEntry{}}

// duplicate registra a entrega e diz se ela repete uma anterior.
func (d *deliveredMemo) duplicate(key string, fromPhone bool, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if now.Sub(d.lastSweep) > time.Hour {
		for k, e := range d.seen {
			if now.Sub(e.at) > deliveredTTL {
				delete(d.seen, k)
			}
		}
		d.lastSweep = now
	}
	prev, ok := d.seen[key]
	if ok && now.Sub(prev.at) <= deliveredTTL && (fromPhone || prev.fromPhone) {
		return true
	}
	d.seen[key] = deliveredEntry{at: now, fromPhone: fromPhone}
	return false
}

func (d *deliveredMemo) has(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.seen[key]
	return ok
}

// hasDeliverableContent: a mensagem traz algo além de chave de grupo/metadados.
func hasDeliverableContent(evt *events.Message) bool {
	for _, f := range messageFields(evt.Message) {
		switch {
		case strings.EqualFold(f, "senderKeyDistributionMessage"),
			strings.EqualFold(f, "fastRatchetKeySenderKeyDistributionMessage"),
			strings.EqualFold(f, "messageContextInfo"):
		default:
			return true
		}
	}
	return false
}

// alreadyDelivered é chamado em todo events.Message, antes de processar.
func (s *Session) alreadyDelivered(evt *events.Message) bool {
	if !phoneResendEnabled || evt.Info.ID == "" || !hasDeliverableContent(evt) {
		return false
	}
	fromPhone := evt.UnavailableRequestID != ""
	if deliveredMessages.duplicate(s.id+"|"+evt.Info.ID, fromPhone, time.Now()) {
		s.log.Debug("mensagem repetida descartada", "id", evt.Info.ID,
			"chat", evt.Info.Chat.String(), "fromPhone", fromPhone)
		return true
	}
	return false
}

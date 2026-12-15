package signaling

import (
	"context"
	"fmt"
	"wacalls/internal/voip/core"
	"wacalls/internal/voip/wanode"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// Blobs de capability (ver=1) que o aparelho do peer lê para decidir tocar. Valores
// alinhados ao WhatsApp Web atual (referência: meowcaller/whatsapp-rust). O byte 5
// era 0xe4 (stale) — clientes atuais ignoravam a chamada em silêncio; passou a 0xe0.
var (
	capabilityOffer      = []byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x13}
	capabilityVideoOffer = []byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xfa, 0x13}
	capabilityPreaccept  = []byte{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x07}
)

// CapabilityOffer expõe a capability de offer (bytes) p/ o pacote call.
var CapabilityOffer = capabilityOffer

// Capabilities do nosso aparelho no offer de GRUPO, na ordem em que são tentadas.
// O servidor recusa a NOSSA entrada com erro 427 quando a versão declarada não é
// aceita, e o valor do WhatsApp Web muda com o tempo:
//   - f1…bb53: WhatsApp Web em 2026-12-15 (preaccept real, com e sem vídeo);
//   - f5…53: WhatsApp Web em 2026-10-03 (bb) e celular (fa); passou a dar 427 em 12/2026;
//   - f7…13: a de 1:1, usada também no grupo pelo meowcaller.
var (
	groupOfferCapabilities = [][]byte{
		{0x01, 0x05, 0xf1, 0x09, 0xe0, 0xbb, 0x53},
		{0x01, 0x05, 0xf5, 0x09, 0xe0, 0xbb, 0x53},
		{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xbb, 0x13},
	}
	groupVideoOfferCapabilities = [][]byte{
		{0x01, 0x05, 0xf1, 0x09, 0xe0, 0xbb, 0x53},
		{0x01, 0x05, 0xf5, 0x09, 0xe0, 0xfa, 0x53},
		{0x01, 0x05, 0xf7, 0x09, 0xe0, 0xfa, 0x13},
	}
)

// GroupOfferCapabilities devolve as capabilities candidatas do offer de grupo.
func GroupOfferCapabilities(video bool) [][]byte {
	if video {
		return groupVideoOfferCapabilities
	}
	return groupOfferCapabilities
}

func BuildOfferStanza(ctx context.Context, sock core.VoipSocket, callID string, callKey []byte, peerJid types.JID, isVideo bool) (waBinary.Node, []types.JID, error) {
	creator := sock.OwnLID()
	if creator.IsEmpty() {
		creator = sock.OwnPN()
	}

	rawDevices, err := sock.GetUSyncDevices(ctx, []types.JID{peerJid})
	if err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("usync devices: %w", err)
	}
	if err := sock.AssertSessions(ctx, rawDevices, false); err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("assert sessions: %w", err)
	}

	destinations, includeDeviceIdentity, err := sock.CreateParticipantNodes(ctx, rawDevices, callKey, waBinary.Attrs{"count": "0"})
	if err != nil {
		return waBinary.Node{}, nil, fmt.Errorf("participant nodes: %w", err)
	}

	var offerContent []waBinary.Node

	if token, err := sock.GetTCToken(ctx, wanode.MustJID(wanode.CleanJID(peerJid.String()))); err == nil && len(token) > 0 {
		// tag CORRETA é "tctoken" (o whatsmeow usa Tag:"tctoken"); com "privacy"
		// o servidor ignora o token e o offer some sem ack.
		offerContent = append(offerContent, waBinary.Node{Tag: "tctoken", Content: token})
	}

	offerContent = append(offerContent,
		waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "8000"}},
		waBinary.Node{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
	)
	capability := capabilityOffer
	if isVideo {
		// Formato atual do WhatsApp Web: enc "h.264" (com ponto), dec "H264" (maiúsc.),
		// SEM o atributo legado "orientation". E capability de vídeo próprio.
		capability = capabilityVideoOffer
		offerContent = append(offerContent, waBinary.Node{Tag: "video", Attrs: waBinary.Attrs{
			"enc": "h.264", "dec": "H264",
			"screen_width": "1920", "screen_height": "1080", "device_orientation": "0",
		}})
	}
	// <destination> é o formato CORRETO do offer (o WaCalls original toca assim —
	// confirmado: preaccept recebido). Trocar por <enc> direto foi regressão.
	offerContent = append(offerContent,
		waBinary.Node{Tag: "net", Attrs: waBinary.Attrs{"medium": "3"}},
		waBinary.Node{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capability},
		waBinary.Node{Tag: "destination", Content: destinations},
		waBinary.Node{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
	)
	if includeDeviceIdentity {
		if di, ok := sock.AccountDeviceIdentityNode(); ok {
			offerContent = append(offerContent, di)
		}
	}

	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:     "offer",
			Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": creator},
			Content: offerContent,
		}},
	}, rawDevices, nil
}

func BuildAcceptStanza(ctx context.Context, sock core.VoipSocket, callID string, callKey []byte, peerJid, callCreator types.JID, isVideo bool) (waBinary.Node, error) {
	if err := sock.AssertSessions(ctx, []types.JID{callCreator}, true); err != nil {
		return waBinary.Node{}, fmt.Errorf("assert creator session: %w", err)
	}

	nodes, includeDeviceIdentity, err := sock.CreateParticipantNodes(ctx, []types.JID{callCreator}, callKey, waBinary.Attrs{"count": "0"})
	if err != nil {
		return waBinary.Node{}, fmt.Errorf("encrypt accept: %w", err)
	}

	encNode := extractEncFromParticipant(nodes)
	if encNode == nil {
		return waBinary.Node{}, fmt.Errorf("no enc node produced for accept")
	}

	acceptContent := []waBinary.Node{
		{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
		{Tag: "net", Attrs: waBinary.Attrs{"medium": "3"}},
		*encNode,
		{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
	}
	if includeDeviceIdentity {
		if di, ok := sock.AccountDeviceIdentityNode(); ok {
			acceptContent = append(acceptContent, di)
		}
	}
	if isVideo {
		acceptContent = append(acceptContent, waBinary.Node{Tag: "video", Attrs: waBinary.Attrs{"enc": "h264"}})
	}

	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": wanode.MustJID(wanode.CleanJID(peerJid.String())), "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:     "accept",
			Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
			Content: acceptContent,
		}},
	}, nil
}

func extractEncFromParticipant(nodes []waBinary.Node) *waBinary.Node {
	for _, n := range nodes {
		n := n
		if n.Tag == "enc" {
			return &n
		}
		for _, c := range wanode.NodeChildren(&n) {
			c := c
			if c.Tag == "enc" {
				return &c
			}
		}
	}
	return nil
}

func BuildTerminateStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return callWrap(peerJid, waBinary.Node{
		Tag:   "terminate",
		Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
	})
}

// BuildTerminateElsewhereStanza avisa os dispositivos do destino que NÃO
// atenderam para pararem de tocar. Quando um device companheiro do destino
// atende, quem originou a chamada precisa fazer esse fan-out — senão os demais
// devices do destino ficam tocando até o timeout (e o reject tardio deles
// chegaria no meio da chamada já ativa).
func BuildTerminateElsewhereStanza(peerJid types.JID, callID string, callCreator types.JID, devices []types.JID) waBinary.Node {
	tos := make([]waBinary.Node, len(devices))
	for i, jid := range devices {
		tos[i] = waBinary.Node{Tag: "to", Attrs: waBinary.Attrs{"jid": jid}}
	}
	return callWrap(peerJid, waBinary.Node{
		Tag:     "terminate",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": callCreator, "reason": "accepted_elsewhere"},
		Content: []waBinary.Node{{Tag: "destination", Content: tos}},
	})
}

// BuildRejectStanza monta o <reject> enviado ao chamador quando recusamos uma
// chamada recebida. Replica EXATAMENTE o RejectCall de referência do whatsmeow:
// o <call> leva from=ownID e to=callFrom (ambos ToNonAD), e o <reject> leva
// call-creator=callFrom e count="0". Sem o from e o count o aparelho do chamador
// não registra a recusa e continua tocando até o timeout.
func BuildRejectStanza(peerJid types.JID, callID string, callCreator, ownJid types.JID) waBinary.Node {
	return waBinary.Node{
		Tag: "call",
		Attrs: waBinary.Attrs{
			"id":   GenerateCallStanzaID(),
			"from": ownJid.ToNonAD(),
			"to":   peerJid.ToNonAD(),
		},
		Content: []waBinary.Node{{
			Tag:   "reject",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator.ToNonAD(), "count": "0"},
		}},
	}
}

func BuildPreacceptStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag:   "preaccept",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
			Content: []waBinary.Node{
				{Tag: "audio", Attrs: waBinary.Attrs{"enc": "opus", "rate": "16000"}},
				{Tag: "encopt", Attrs: waBinary.Attrs{"keygen": "2"}},
				{Tag: "capability", Attrs: waBinary.Attrs{"ver": "1"}, Content: capabilityPreaccept},
			},
		}},
	}
}

func CreateCallAck(nodeID string, peerJid types.JID, typ string) waBinary.Node {
	return waBinary.Node{
		Tag:   "ack",
		Attrs: waBinary.Attrs{"id": nodeID, "to": peerJid, "class": "call", "type": typ},
	}
}

type RelayLatencyEntry struct {
	RelayName    string
	Latency      int
	AddressBytes []byte
}

func BuildRelayLatencyStanza(peerJid types.JID, callID string, callCreator types.JID, relays []RelayLatencyEntry, destinationJids []types.JID) waBinary.Node {
	seen := map[string]bool{}
	var teNodes []waBinary.Node
	for _, r := range relays {
		if r.RelayName == "" || seen[r.RelayName] {
			continue
		}
		seen[r.RelayName] = true
		encodedLatency := 0x2000000 + r.Latency
		te := waBinary.Node{
			Tag:   "te",
			Attrs: waBinary.Attrs{"latency": fmt.Sprintf("%d", encodedLatency), "relay_name": r.RelayName},
		}
		if len(r.AddressBytes) > 0 {
			te.Content = r.AddressBytes
		}
		teNodes = append(teNodes, te)
	}

	content := append([]waBinary.Node(nil), teNodes...)
	if len(destinationJids) > 0 {
		var dst []waBinary.Node
		for _, jid := range destinationJids {
			dst = append(dst, waBinary.Node{Tag: "to", Attrs: waBinary.Attrs{"jid": jid}})
		}
		content = append(content, waBinary.Node{Tag: "destination", Content: dst})
	}

	return callWrap(wanode.MustJID(wanode.CleanJID(peerJid.String())), waBinary.Node{
		Tag:     "relaylatency",
		Attrs:   waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
		Content: content,
	})
}

func BuildTransportStanza(peerJid types.JID, callID string, callCreator types.JID) waBinary.Node {
	return callWrap(wanode.MustJID(wanode.CleanJID(peerJid.String())), waBinary.Node{
		Tag: "transport",
		Attrs: waBinary.Attrs{
			"call-id": callID, "call-creator": callCreator,
			"transport-message-type": "0", "p2p-cand-round": "0",
		},
		Content: []waBinary.Node{{Tag: "net", Attrs: waBinary.Attrs{"medium": "2", "protocol": "0"}}},
	})
}

func BuildMuteV2Stanza(peerDeviceJid types.JID, callID string, callCreator types.JID, muteState int) waBinary.Node {
	return waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerDeviceJid, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag: "mute_v2",
			Attrs: waBinary.Attrs{
				"call-id": callID, "call-creator": callCreator,
				"mute-state": fmt.Sprintf("%d", muteState),
			},
		}},
	}
}

func BuildAcceptReceiptStanza(peerDeviceJid types.JID, acceptMsgID, callID string, callCreator, ourJid types.JID) waBinary.Node {
	return waBinary.Node{
		Tag:   "receipt",
		Attrs: waBinary.Attrs{"to": peerDeviceJid, "id": acceptMsgID, "from": ourJid},
		Content: []waBinary.Node{{
			Tag:   "accept",
			Attrs: waBinary.Attrs{"call-id": callID, "call-creator": callCreator},
		}},
	}
}

func callWrap(to types.JID, inner waBinary.Node) waBinary.Node {
	return waBinary.Node{
		Tag:     "call",
		Attrs:   waBinary.Attrs{"to": to, "id": GenerateCallStanzaID()},
		Content: []waBinary.Node{inner},
	}
}

package call

import (
	"context"
	"strings"
	"wacalls/internal/voip/core"
	"wacalls/internal/voip/media"
	"wacalls/internal/voip/signaling"
	"wacalls/internal/voip/wanode"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// callerPn é o telefone real (PN) do chamador quando o offer o traz (atributo
// caller_pn, exposto pelo whatsmeow em CallOffer.CallCreatorAlt). Vem vazio quando
// só há LID. Guardamos em CallInfo.CallerPn p/ não depender do mapa local de LID.
func (m *CallManager) HandleCallOffer(ctx context.Context, node *waBinary.Node, peerJid types.JID, callerPn string) {
	info := signaling.ExtractNodeInfo(node)
	if info == nil {
		return
	}
	callID := info.CallID
	creator := wanode.AttrString(info.InnerNode.Attrs, "call-creator")
	if creator == "" {
		creator = peerJid.String()
	}
	isVideo := hasChildTag(info.InnerNode, "video")

	callKey, err := signaling.DecryptCallKeyInNode(ctx, m.sock, info.InnerNode, peerJid)
	if err != nil {
		m.log.Error("offer decrypt call key", "err", err)
	}
	// O offer de ENTRADA traz o <relay> no formato te2 (igual ao ack da saída).
	// ExtractRelayEndpoints é do formato antigo (ip/token) e dava 0 relays = sem
	// áudio. ParseRelayFromAck lê o te2 corretamente.
	parsed := signaling.ParseRelayFromAck(info.InnerNode)

	mediaType := core.CallMediaTypeAudio
	if isVideo {
		mediaType = core.CallMediaTypeVideo
	}

	m.mu.Lock()
	call := NewIncomingCall(callID, peerJid.String(), creator, callerPn, mediaType)
	if callKey != nil {
		call.EncryptionKey = callKey
	}
	if len(parsed.Relays) > 0 {
		call.RelayData = &core.RelayData{
			Endpoints:       parsed.Relays,
			ParticipantJids: parsed.ParticipantJids,
			UUID:            parsed.UUID,
			SelfPid:         parsed.SelfPid,
			PeerPid:         parsed.PeerPid,
			HbhKey:          parsed.HbhKey,
		}
	}
	m.currentCall = call
	m.initialTransportSent = false

	selfJid := m.sock.OwnLID()
	sj := selfJid.String()
	if selfJid.IsEmpty() {
		sj = m.sock.OwnPN().String()
	}
	m.selfSsrc = media.GenerateSecureSsrc(callID, sj, 0)
	m.rtpSession = m.newAudioRtpLocked(m.selfSsrc)
	m.peerSsrcs = []uint32{media.GenerateSecureSsrc(callID, peerJid.String(), 0)}
	// SSRC/SRTP a partir dos participantes do relay (igual à saída em HandleCallAck)
	ourBase := wanode.CleanJID(m.ownCredJid())
	if len(parsed.ParticipantJids) > 0 {
		ourDeviceJid := ensureDeviceJid(findOurDevice(parsed.ParticipantJids, ourBase, m.ownCredJid()))
		m.selfSsrc = media.GenerateSecureSsrc(callID, ourDeviceJid, 0)
		m.rtpSession = m.newAudioRtpLocked(m.selfSsrc)
		if peer := firstPeerDevice(parsed.ParticipantJids, ourBase); peer != "" {
			m.peerSsrcs = []uint32{media.GenerateSecureSsrc(callID, ensureDeviceJid(peer), 0)}
		}
	}
	m.initCodec()
	if callKey != nil && len(parsed.Relays) > 0 {
		m.initSrtpKeysLocked()
	}
	m.mu.Unlock()

	preaccept := signaling.BuildPreacceptStanza(peerJid, callID, wanode.MustJID(creator))
	if err := m.sock.SendNode(ctx, preaccept); err != nil {
		m.log.Error("send preaccept", "err", err)
	}

	if m.OnIncoming != nil {
		m.OnIncoming(call)
	}
	m.mu.Lock()
	m.emitState()
	m.mu.Unlock()
	m.log.Info("incoming call", "call_id", callID, "peer", peerJid.String(), "video", isVideo, "relays", len(parsed.Relays))
}

func (m *CallManager) HandleCallAccept(ctx context.Context, node *waBinary.Node, peerJid types.JID) {
	m.mu.Lock()
	call := m.currentCall
	// Chamada RECEBIDA ainda tocando aqui: quem liga nunca manda <accept>, então
	// este accept é de outro aparelho da PRÓPRIA conta (ex.: atendeu no celular).
	// Encerra localmente (sem stanza: a chamada segue viva no celular).
	if call != nil && call.Direction == core.CallDirectionIncoming && call.CanAccept() {
		m.log.Info("incoming call accepted on another device of this account",
			"call_id", call.CallID, "by", peerJid.String())
		_ = call.ApplyTransition(Transition{Type: TransitionTerminated, Reason: core.EndCallReasonAcceptedElsewhere})
		ended := call
		m.emitState()
		m.mu.Unlock()
		if m.OnEnded != nil {
			m.OnEnded(ended)
		}
		m.cleanupMedia()
		return
	}
	// First accept wins: um accept posterior de OUTRO device (sibling) não pode
	// trocar acceptedByJid nem rekey o SRTP com a mídia já estabelecida. Um retry
	// do MESMO device passa: o primeiro accept pode ter trazido uma call key que
	// não decifrou (desync de sessão signal) e a retransmissão é a única chance de
	// reparar a chave.
	if accepted := m.acceptedByJid; accepted != "" && accepted != peerJid.String() {
		m.mu.Unlock()
		m.log.Info("accept from another device ignored", "accepted_by", accepted, "from", peerJid.String())
		return
	}
	m.mu.Unlock()
	if call == nil {
		return
	}
	info := signaling.ExtractNodeInfo(node)
	if info == nil {
		return
	}

	if signaling.NeedsDecryption(info.Tag) {
		if peerKey, err := signaling.DecryptCallKeyInNode(ctx, m.sock, info.InnerNode, peerJid); err == nil && peerKey != nil {
			m.mu.Lock()
			if call.EncryptionKey != nil && !equalBytes(call.EncryptionKey, peerKey) {
				m.reinitSrtpLocked(peerKey, peerJid)
			}
			m.mu.Unlock()
		}
	}

	m.mu.Lock()
	_ = call.ApplyTransition(Transition{Type: TransitionRemoteAccepted})
	m.emitState()
	firstAccept := m.acceptedByJid == ""
	m.acceptedByJid = peerJid.String()
	if m.peerSsrcs == nil || !m.actualPeerSet {
		peerDeviceJid := ensureDeviceJid(peerJid.String())
		m.peerSsrcs = []uint32{media.GenerateSecureSsrc(call.CallID, peerDeviceJid, 0)}
	}
	m.relay.SetSubscriptionSsrc(firstSsrc(m.peerSsrcs))
	m.initSrtpKeysLocked()
	hasConn := m.relay.HasConnection()
	relayData := call.RelayData
	// Só no PRIMEIRO accept fazemos o fan-out do "accepted_elsewhere" para os
	// demais devices do destino (os que não atenderam) pararem de tocar.
	var siblings []types.JID
	if firstAccept {
		for _, dev := range m.calleeDevices {
			if dev.String() != peerJid.String() {
				siblings = append(siblings, dev)
			}
		}
	}
	basePeer := call.PeerJid
	m.mu.Unlock()

	m.log.Info("remote accepted call", "call_id", call.CallID, "peer", peerJid.String(),
		"relay_connected", hasConn, "relay_endpoints", relayEndpointCount(relayData))

	m.relay.ResendSubscriptions()

	callID := call.CallID
	creator := wanode.MustJID(call.CallCreator)
	if len(siblings) > 0 {
		elsewhere := signaling.BuildTerminateElsewhereStanza(wanode.MustJID(basePeer), callID, creator, siblings)
		if err := m.sock.SendNode(ctx, elsewhere); err != nil {
			m.log.Warn("accepted_elsewhere fanout failed; sibling devices may keep ringing",
				"call_id", callID, "err", err)
		} else {
			m.log.Info("accepted_elsewhere sent to non-answering devices", "call_id", callID, "devices", len(siblings))
		}
	}
	transport := waBinary.Node{
		Tag:   "call",
		Attrs: waBinary.Attrs{"to": peerJid, "id": signaling.GenerateCallStanzaID()},
		Content: []waBinary.Node{{
			Tag: "transport",
			Attrs: waBinary.Attrs{
				"call-id": callID, "call-creator": creator,
				"transport-message-type": "1", "p2p-cand-round": "1",
			},
			Content: []waBinary.Node{{Tag: "net", Attrs: waBinary.Attrs{"medium": "2", "protocol": "0"}}},
		}},
	}
	_ = m.sock.SendNode(ctx, transport)
	_ = m.sock.SendNode(ctx, signaling.BuildMuteV2Stanza(peerJid, callID, creator, 0))
	if acceptMsgID := wanode.AttrString(node.Attrs, "id"); acceptMsgID != "" {
		ourJid := m.sock.OwnLID()
		if ourJid.IsEmpty() {
			ourJid = m.sock.OwnPN()
		}
		_ = m.sock.SendNode(ctx, signaling.BuildAcceptReceiptStanza(peerJid, acceptMsgID, callID, creator, ourJid))
	}

	if hasConn {
		m.mu.Lock()
		if err := call.ApplyTransition(Transition{Type: TransitionMediaConnected}); err == nil {
			m.emitState()
			m.startMediaSendLoopLocked()
			m.log.Info("call ACTIVE (media path established)", "call_id", call.CallID, "audio", m.codec != nil)
		}
		m.mu.Unlock()
	} else if relayData != nil {
		m.connectRelays(relayData.Endpoints)
	}
}

func (m *CallManager) HandleCallTransport(ctx context.Context, node *waBinary.Node, peerJid types.JID) {
	m.mu.Lock()
	call := m.currentCall
	m.mu.Unlock()
	if call == nil {
		return
	}
	info := signaling.ExtractNodeInfo(node)
	if info == nil {
		return
	}
	relays := signaling.ExtractRelayEndpoints(info.InnerNode)
	if len(relays) > 0 && !m.relay.HasConnection() {
		m.mu.Lock()
		if call.RelayData == nil {
			call.RelayData = &core.RelayData{}
		}
		call.RelayData.Endpoints = relays
		m.mu.Unlock()
		m.connectRelays(relays)
	}
}

func (m *CallManager) HandleCallAck(ctx context.Context, node *waBinary.Node) {
	if t := wanode.AttrString(node.Attrs, "type"); t != "offer" {
		return
	}
	if e := wanode.AttrString(node.Attrs, "error"); e != "" {
		m.log.Error("offer ack error", "error", e)
		return
	}
	parsed := signaling.ParseRelayFromAck(node)
	m.log.Info("offer ack received", "relays", len(parsed.Relays), "participants", len(parsed.ParticipantJids))
	if len(parsed.Relays) == 0 {
		return
	}

	m.mu.Lock()
	call := m.currentCall
	if call == nil {
		m.mu.Unlock()
		return
	}
	call.RelayData = &core.RelayData{
		Endpoints:       parsed.Relays,
		ParticipantJids: parsed.ParticipantJids,
		UUID:            parsed.UUID,
		SelfPid:         parsed.SelfPid,
		PeerPid:         parsed.PeerPid,
		HbhKey:          parsed.HbhKey,
	}

	ourBase := wanode.CleanJID(m.ownCredJid())
	if len(parsed.ParticipantJids) > 0 {
		ourDeviceJid := ensureDeviceJid(findOurDevice(parsed.ParticipantJids, ourBase, m.ownCredJid()))
		newSelf := media.GenerateSecureSsrc(call.CallID, ourDeviceJid, 0)
		if newSelf != m.selfSsrc {
			m.selfSsrc = newSelf
			m.rtpSession = m.newAudioRtpLocked(newSelf)
		}
		if peer := firstPeerDevice(parsed.ParticipantJids, ourBase); peer != "" {
			m.peerSsrcs = []uint32{media.GenerateSecureSsrc(call.CallID, ensureDeviceJid(peer), 0)}
		}
		if call.EncryptionKey != nil {
			m.initSrtpKeysLocked()
		}
	}
	isInitiator := call.IsInitiator()
	peer := wanode.MustJID(call.PeerJid)
	callID := call.CallID
	creator := wanode.MustJID(call.CallCreator)
	sendPreaccept := isInitiator && !m.outgoingPreacceptSent
	if sendPreaccept {
		m.outgoingPreacceptSent = true
	}
	endpoints := parsed.Relays
	m.mu.Unlock()

	if sendPreaccept {
		_ = m.sock.SendNode(ctx, signaling.BuildPreacceptStanza(peer, callID, creator))
	}
	m.connectRelays(endpoints)
}

func (m *CallManager) HandleCallTerminate(node *waBinary.Node) {
	m.mu.Lock()
	call := m.currentCall
	if call == nil {
		m.mu.Unlock()
		return
	}
	sender := wanode.AttrString(node.Attrs, "from")
	info := signaling.ExtractNodeInfo(node)
	reason := core.EndCallReasonUserEnded
	if info != nil {
		if r := wanode.AttrString(info.InnerNode.Attrs, "reason"); r != "" {
			reason = core.EndCallReason(r)
		}
	}

	// Um device secundário hosted.lid vinculado à nossa própria conta pode responder
	// ao offer de entrada com "uncallable" antes de o operador atender. O evento
	// tipado CallReject do whatsmeow não preserva o atributo externo platform=capi,
	// então usamos a identidade hosted.lid que permanece disponível. Esse reject
	// descreve somente a incapacidade do sibling; o chamador original segue tocando.
	if call.Direction == core.CallDirectionIncoming && call.CanAccept() &&
		reason == core.EndCallReasonUncallable && info != nil &&
		strings.HasSuffix(strings.ToLower(sender), "@hosted.lid") &&
		sender != call.CallCreator && sender != call.PeerJid {
		m.mu.Unlock()
		m.log.Info("uncallable from secondary hosted device ignored",
			"call_id", call.CallID, "from", sender, "call_creator", call.CallCreator)
		return
	}

	// Depois de um accept, só o device que atendeu pode encerrar. Um sibling que
	// continuou tocando eventualmente dá timeout e manda o próprio reject/terminate,
	// que não pode derrubar a chamada já ativa.
	if m.acceptedByJid != "" && sender != "" && sender != m.acceptedByJid && !call.IsEnded() {
		m.mu.Unlock()
		m.log.Info("terminate from non-answering device ignored",
			"call_id", call.CallID, "from", sender, "accepted_by", m.acceptedByJid)
		return
	}
	m.log.Info("call terminated by peer", "call_id", call.CallID, "reason", string(reason))
	_ = call.ApplyTransition(Transition{Type: TransitionTerminated, Reason: reason})
	ended := call
	m.emitState()
	m.mu.Unlock()

	if m.OnEnded != nil {
		m.OnEnded(ended)
	}
	m.cleanupMedia()
}

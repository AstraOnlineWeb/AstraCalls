package call

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"wacalls/internal/voip/signaling"

	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/types"
)

// groupAckSock simula o servidor: recusa a nossa entrada com selfErr(capability).
type groupAckSock struct {
	fakeSock
	self    types.JID
	selfErr func(cap []byte) string
	caps    [][]byte
	callIDs []string
}

func (g *groupAckSock) OwnLID() types.JID { return g.self }
func (g *groupAckSock) GetUSyncDevices(_ context.Context, jids []types.JID) ([]types.JID, error) {
	out := []types.JID{jids[0]}
	if jids[0].User == g.self.User {
		out = append(out, g.self)
	}
	return out, nil
}
func (g *groupAckSock) Query(_ context.Context, node waBinary.Node) (*waBinary.Node, error) {
	offer := node.GetChildByTag("offer")
	g.callIDs = append(g.callIDs, offer.AttrGetter().String("call-id"))
	info := offer.GetChildByTag("group_info")
	for _, u := range info.GetChildrenByTag("user") {
		for _, d := range u.GetChildrenByTag("device") {
			if c, ok := d.GetOptionalChildByTag("capability"); ok {
				g.caps = append(g.caps, c.Content.([]byte))
			}
		}
	}
	attrs := waBinary.Attrs{"jid": g.self.ToNonAD()}
	if e := g.selfErr(g.caps[len(g.caps)-1]); e != "" {
		attrs["error"] = e
	}
	return &waBinary.Node{Tag: "ack", Content: []waBinary.Node{{Tag: "group_info", Content: []waBinary.Node{
		{Tag: "user", Attrs: attrs},
		// erro de OUTRO participante não pode derrubar a chamada
		{Tag: "user", Attrs: waBinary.Attrs{"jid": types.NewJID("222", types.HiddenUserServer), "error": "427"}},
	}}}}, nil
}

func TestStartGroupCallRetriesRefusedCapability(t *testing.T) {
	groupAudioCapIndex.Store(0)
	defer groupAudioCapIndex.Store(0)
	caps := signaling.GroupOfferCapabilities(false)
	self := types.JID{User: "111", Device: 63, Server: types.HiddenUserServer}
	targets := []types.JID{types.NewJID("222", types.HiddenUserServer), types.NewJID("333", types.HiddenUserServer)}
	sock := &groupAckSock{self: self, selfErr: func(c []byte) string {
		if bytes.Equal(c, caps[2]) {
			return ""
		}
		return "427"
	}}
	m := NewGroupCallManager(sock, slog.Default())
	id, err := m.StartGroupCall(context.Background(), targets, types.JID{}, false)
	if err != nil || len(sock.caps) != 3 {
		t.Fatalf("err=%v tentativas=%d, quero sucesso na 3ª", err, len(sock.caps))
	}
	if id != sock.callIDs[2] || m.CallID() != id || sock.callIDs[0] == sock.callIDs[1] {
		t.Fatalf("call-id devolvido %s, enviados %v", id, sock.callIDs)
	}
	// a próxima chamada começa pela que funcionou
	sock.caps = nil
	if _, err = m.StartGroupCall(context.Background(), targets, types.JID{}, false); err != nil || len(sock.caps) != 1 {
		t.Fatalf("2ª chamada: err=%v tentativas=%d", err, len(sock.caps))
	}
}

func TestStartGroupCallReportsRefusal(t *testing.T) {
	self := types.JID{User: "111", Device: 63, Server: types.HiddenUserServer}
	targets := []types.JID{types.NewJID("222", types.HiddenUserServer), types.NewJID("333", types.HiddenUserServer)}
	for code, tries := range map[string]int{"427": 3, "411": 1} {
		sock := &groupAckSock{self: self, selfErr: func([]byte) string { return code }}
		m := NewGroupCallManager(sock, slog.Default())
		_, err := m.StartGroupCall(context.Background(), targets, types.JID{}, true)
		if err == nil || !strings.Contains(err.Error(), code) || len(sock.caps) != tries || m.CallID() != "" {
			t.Errorf("%s: err=%v tentativas=%d callID=%q", code, err, len(sock.caps), m.CallID())
		}
	}
}

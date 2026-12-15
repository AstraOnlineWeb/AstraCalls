package call

import (
	"bytes"
	"context"
	"errors"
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

func TestStartGroupCallAck(t *testing.T) {
	self := types.JID{User: "111", Device: 63, Server: types.HiddenUserServer}
	targets := []types.JID{types.NewJID("222", types.HiddenUserServer), types.NewJID("333", types.HiddenUserServer)}
	for _, code := range []string{"", "427", "411"} {
		sock := &groupAckSock{self: self, selfErr: func([]byte) string { return code }}
		m := NewGroupCallManager(sock, slog.Default())
		id, err := m.StartGroupCall(context.Background(), targets, types.JID{}, false)
		if len(sock.caps) != 1 || !bytes.Equal(sock.caps[0], signaling.CapabilityGroupOffer) {
			t.Fatalf("%q: capabilities enviadas %x", code, sock.caps)
		}
		if code == "" {
			if err != nil || id == "" || m.CallID() != id {
				t.Errorf("aceita: id=%q callID=%q err=%v", id, m.CallID(), err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), code) || m.CallID() != "" {
			t.Errorf("%s: err=%v callID=%q", code, err, m.CallID())
		}
		if errors.Is(err, ErrGroupCallingNotEnabled) != (code == "427") {
			t.Errorf("%s: tipo de erro errado: %v", code, err)
		}
	}
}

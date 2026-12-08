package call

import (
	"context"
	"testing"
	"time"

	"wacalls/internal/voip/core"
	"wacalls/internal/voip/transport"

	waBinary "go.mau.fi/whatsmeow/binary"
)

// Porte dos testes do JotaDev66/WaCalls#70: mídia do relay perdida com a
// chamada de pé encerra a chamada e avisa o outro lado com <terminate>.

type mlSocket struct {
	core.VoipSocket
	sent chan waBinary.Node
}

func (s *mlSocket) Query(_ context.Context, node waBinary.Node) (*waBinary.Node, error) {
	s.sent <- node
	return nil, nil
}

type mlRelay struct {
	onLost   func()
	cleanups int
}

func (r *mlRelay) SetSsrc(uint32)                                            {}
func (r *mlRelay) SetSubscriptionSsrc(uint32)                                {}
func (r *mlRelay) SetStreamSsrcs(_, _ []uint32)                              {}
func (r *mlRelay) SetGroupAllocate(func(string, int, []byte, []byte) []byte) {}
func (r *mlRelay) SetOnConnected(func(ip string, port int))                  {}
func (r *mlRelay) SetOnReceive(func(data []byte))                            {}
func (r *mlRelay) SetOnLost(fn func())                                       { r.onLost = fn }
func (r *mlRelay) ResendSubscriptions()                                      {}
func (r *mlRelay) ConfigureRelays([]transport.RelayConfig)                   {}
func (r *mlRelay) Broadcast([]byte)                                          {}
func (r *mlRelay) BufferedAmount() uint64                                    { return 0 }
func (r *mlRelay) HasConnection() bool                                       { return false }
func (r *mlRelay) ConnectedCount() int                                       { return 0 }
func (r *mlRelay) Cleanup()                                                  { r.cleanups++ }

var _ RelayTransport = (*mlRelay)(nil)

func newMediaLossManager(t *testing.T, state core.CallState) (*CallManager, *mlSocket, *mlRelay, chan *CallInfo) {
	t.Helper()
	sock := &mlSocket{sent: make(chan waBinary.Node, 4)}
	m := NewCallManager(sock, nil)
	relay := &mlRelay{}
	relay.SetOnLost(func() { m.onRelayLost() })
	m.relay = relay
	call := NewOutgoingCall("CID", "5511999998888@s.whatsapp.net", "5511888887777@s.whatsapp.net", core.CallMediaTypeAudio)
	call.StateData.State = state
	m.currentCall = call
	ended := make(chan *CallInfo, 1)
	m.OnEnded = func(c *CallInfo) { ended <- c }
	return m, sock, relay, ended
}

func TestRelayLossTerminatesActiveCall(t *testing.T) {
	for _, st := range []core.CallState{core.CallStateActive, core.CallStateOnHold} {
		m, sock, relay, ended := newMediaLossManager(t, st)
		relay.onLost()
		select {
		case node := <-sock.sent:
			inner, ok := node.Content.([]waBinary.Node)
			if node.Tag != "call" || !ok || len(inner) != 1 || inner[0].Tag != "terminate" || inner[0].Attrs["call-id"] != "CID" {
				t.Fatalf("%s: esperava <call><terminate call-id=CID/></call>, veio %v", st, node)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: nenhum <terminate> após perder a mídia", st)
		}
		select {
		case c := <-ended:
			if c.StateData.EndReason != core.EndCallReasonFailed {
				t.Fatalf("%s: motivo %q, esperava failed", st, c.StateData.EndReason)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: chamada não foi encerrada", st)
		}
		if relay.cleanups == 0 {
			t.Fatalf("%s: relay não foi limpo", st)
		}
		_ = m
	}
}

func TestRelayLossIgnoredBeforeMediaIsUp(t *testing.T) {
	m, sock, relay, _ := newMediaLossManager(t, core.CallStateConnecting)
	relay.onLost()
	select {
	case node := <-sock.sent:
		t.Fatalf("stanza inesperado ainda conectando: %v", node)
	case <-time.After(150 * time.Millisecond):
	}
	if m.CurrentCall().IsEnded() {
		t.Fatal("chamada não pode acabar antes da mídia subir")
	}
}

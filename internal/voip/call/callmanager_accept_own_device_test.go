package call

import (
	"context"
	"testing"

	"wacalls/internal/voip/core"

	"go.mau.fi/whatsmeow/types"
)

// #57: chamada recebida atendida no celular da própria conta. O <accept> que
// chega aqui é do nosso celular; a chamada tem que sair do painel
// (accepted_elsewhere), não ficar tocando até o timeout.
func TestIncomingAcceptedOnOwnDeviceEndsLocally(t *testing.T) {
	m := incomingRingingManager()
	var got *CallInfo
	m.OnEnded = func(c *CallInfo) { got = c }

	own := types.NewJID("556281242283", types.DefaultUserServer)
	own.Device = 3
	m.HandleCallAccept(context.Background(),
		terminalCallNode("accept", own.String(), "smbi", ""), own)

	if got == nil {
		t.Fatal("accept de outro aparelho da conta deveria encerrar a chamada aqui")
	}
	if got.StateData.EndReason != core.EndCallReasonAcceptedElsewhere {
		t.Fatalf("motivo %q, esperava accepted_elsewhere", got.StateData.EndReason)
	}
	if m.acceptedByJid != "" {
		t.Fatalf("não deveria marcar acceptedByJid, veio %q", m.acceptedByJid)
	}
	// o terminate do chamador que vem depois não pode reviver nem quebrar nada
	m.HandleCallTerminate(terminalCallNode("terminate", testIncomingPeer, "android", ""))
}

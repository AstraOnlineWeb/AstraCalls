package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"

	waLog "go.mau.fi/whatsmeow/util/log"
)

type server struct {
	broker    *Broker
	queue     *transferQueue // fila/trava das transferências (transferqueue.go); use transfers()
	queueOnce sync.Once
	sessions  *SessionManager
	log       *slog.Logger
	staticDir string
	sipGW     *SIPGateway
	apiMux    *http.ServeMux // usado pelo MCP para despachar as ferramentas em processo
	// apiHandler = apiMux + agendamento (sendAt); o MCP usa este (agenda também)
	apiHandler http.Handler
}

// newServer monta o provedor de banco (Postgres, 1 banco por sessão no estilo
// WAHA), abre o banco principal e inicializa o gerenciador de sessões.
func newServer(ctx context.Context, pgURL, pgNamespace, staticDir string, maxCalls int, log *slog.Logger) (*server, error) {
	waLogger := waLog.Noop
	if log.Enabled(ctx, slog.LevelDebug) {
		waLogger = waLog.Stdout("WA", "DEBUG", true)
	}
	// captura o nonce do catálogo Business (notification que o whatsmeow não trata)
	waLogger = newNonceTapLogger(waLogger)

	provider, err := newDBProvider(ctx, pgURL, pgNamespace, waLogger, log)
	if err != nil {
		return nil, err
	}

	mainDB, err := provider.openMainDB(ctx)
	if err != nil {
		return nil, err
	}
	store, err := newSessionStore(ctx, mainDB)
	if err != nil {
		return nil, err
	}

	broker := NewBroker()
	mgr := newSessionManager(ctx, provider, broker, store, waLogger, log, maxCalls)
	broker.SessionsFn = mgr.infos
	broker.AccountForSession = mgr.accountIDForSession
	broker.HostForSession = mgr.hostForSession
	broker.InboxForSession = mgr.inboxIDForSession

	// Gateway SIP: o PBX/softphone do cliente se registra aqui (modelo Wavoip).
	// Endereço configurável por WACALLS_SIP_ADDR (padrão 0.0.0.0:5060).
	sipAddr := os.Getenv("WACALLS_SIP_ADDR")
	if sipAddr == "" {
		sipAddr = "0.0.0.0:5060"
	}
	sipGateway, err := NewSIPGateway(mgr, log)
	if err != nil {
		log.Error("SIP gateway init failed", "err", err)
	} else {
		mgr.sipInbound = sipGateway.handleInboundCall
		mgr.sipAgentCount = sipGateway.agentCount
		mgr.sipExtApply = sipGateway.applyExtRegistration
		mgr.sipExtRemove = sipGateway.removeExtRegistration
		_ = sipGateway.Start(ctx, sipAddr)
	}

	return &server{broker: broker, sessions: mgr, log: log, staticDir: staticDir, sipGW: sipGateway}, nil
}

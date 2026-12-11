package main

import (
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
)

// Lista de IPs permitidos no gateway SIP (#40). A 5060 exposta recebe varredura
// constante de scanners; com WACALLS_SIP_ALLOWED_IPS (IPs e/ou CIDRs separados
// por vírgula) o pacote de fora da lista é descartado SEM resposta (não confirma
// que há SIP ali) e só aparece em log DEBUG. Vazia = aceita de qualquer origem
// (comportamento antigo). Os hosts dos PBX externos do modelo 2 (sip-ext) são
// liberados automaticamente.

type sipAllowList struct {
	prefixes []netip.Prefix

	mu    sync.Mutex
	cache map[string]sipAllowDecision // ip -> decisão (evita DNS por pacote)
}

type sipAllowDecision struct {
	ok  bool
	exp time.Time
}

const sipAllowCacheTTL = 5 * time.Minute

func parseSIPAllowList(v string) *sipAllowList {
	l := &sipAllowList{cache: map[string]sipAllowDecision{}}
	for _, f := range strings.Split(v, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if p, err := netip.ParsePrefix(f); err == nil {
			l.prefixes = append(l.prefixes, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(f); err == nil {
			l.prefixes = append(l.prefixes, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
		}
	}
	return l
}

func (l *sipAllowList) enabled() bool { return l != nil && len(l.prefixes) > 0 }

// listed diz se o IP está na lista configurada.
func (l *sipAllowList) listed(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range l.prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// allowed decide para a origem do pacote; extra é a checagem dos PBX externos
// (com DNS), feita só para quem não está na lista e guardada em cache.
func (l *sipAllowList) allowed(ip string, extra func(string) bool, now time.Time) bool {
	if !l.enabled() || l.listed(ip) {
		return true
	}
	l.mu.Lock()
	if d, ok := l.cache[ip]; ok && now.Before(d.exp) {
		l.mu.Unlock()
		return d.ok
	}
	l.mu.Unlock()
	ok := extra != nil && extra(ip)
	l.mu.Lock()
	if len(l.cache) > 10000 {
		l.cache = map[string]sipAllowDecision{}
	}
	l.cache[ip] = sipAllowDecision{ok: ok, exp: now.Add(sipAllowCacheTTL)}
	l.mu.Unlock()
	return ok
}

var sipAllowed = parseSIPAllowList(os.Getenv("WACALLS_SIP_ALLOWED_IPS"))

// extPBXSource diz se o IP é de um PBX externo configurado (modelo 2).
func (gw *SIPGateway) extPBXSource(ip string) bool {
	gw.mu.RLock()
	hosts := make([]string, 0, len(gw.extRegs))
	for _, r := range gw.extRegs {
		hosts = append(hosts, r.host())
	}
	gw.mu.RUnlock()
	for _, h := range hosts {
		if pbxHostMatches(h, ip) {
			return true
		}
	}
	return false
}

// allowSIP embrulha um handler do servidor SIP com a lista de IPs permitidos.
func (gw *SIPGateway) allowSIP(h func(*sip.Request, sip.ServerTransaction)) func(*sip.Request, sip.ServerTransaction) {
	return func(req *sip.Request, tx sip.ServerTransaction) {
		ip := sourceIPOf(req.Source())
		if !sipAllowed.allowed(ip, gw.extPBXSource, time.Now()) {
			gw.log.Debug("SIP: origem fora de WACALLS_SIP_ALLOWED_IPS, descartado", "method", string(req.Method), "source", ip)
			return
		}
		h(req, tx)
	}
}

package main

import (
	"strings"

	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waWa6"
	"go.mau.fi/whatsmeow/store"
)

// configureDeviceIdentity define como o dispositivo vinculado aparece no celular
// (Dispositivos conectados). Sem isto o whatsmeow se apresenta como
// "whatsmeow" com plataforma desconhecida — assinatura óbvia de cliente não
// oficial. Vale só para pareamentos NOVOS (o nome vai no registro do device).
//
//	WACALLS_DEVICE_NAME    nome exibido (default "Windows")
//	WACALLS_DEVICE_BROWSER chrome | edge | firefox | safari | desktop (default chrome)
func configureDeviceIdentity() (name, browser string) {
	name = strings.TrimSpace(envStr("WACALLS_DEVICE_NAME", "Windows"))
	browser = strings.ToLower(strings.TrimSpace(envStr("WACALLS_DEVICE_BROWSER", "chrome")))
	platform, ok := map[string]waCompanionReg.DeviceProps_PlatformType{
		"chrome":  waCompanionReg.DeviceProps_CHROME,
		"edge":    waCompanionReg.DeviceProps_EDGE,
		"firefox": waCompanionReg.DeviceProps_FIREFOX,
		"safari":  waCompanionReg.DeviceProps_SAFARI,
		"desktop": waCompanionReg.DeviceProps_DESKTOP,
	}[browser]
	if !ok {
		browser, platform = "chrome", waCompanionReg.DeviceProps_CHROME
	}
	store.DeviceProps.Os = &name
	store.DeviceProps.PlatformType = platform.Enum()
	return name, browser
}

// configureUserAgentPlatform (EXPERIMENTAL, desligado por padrão) troca a
// plataforma que o AstraCalls anuncia ao conectar. Com android/smb_android
// (conta Business) ou ios/smb_ios, o WhatsApp passa a entregar mídia de
// VISUALIZAÇÃO ÚNICA aos aparelhos conectados (relatos de dez/2026). RISCO:
// houve números banidos usando isto; teste só em número descartável.
//
//	WACALLS_UA_PLATFORM = web (padrão) | android | smb_android | ios | smb_ios | ipad
//
// Vale para todas as sessões do processo, a partir da próxima conexão.
func configureUserAgentPlatform() string {
	v := strings.ToLower(strings.TrimSpace(envStr("WACALLS_UA_PLATFORM", "web")))
	p, ok := map[string]waWa6.ClientPayload_UserAgent_Platform{
		"android":     waWa6.ClientPayload_UserAgent_ANDROID,
		"smb_android": waWa6.ClientPayload_UserAgent_SMB_ANDROID,
		"ios":         waWa6.ClientPayload_UserAgent_IOS,
		"smb_ios":     waWa6.ClientPayload_UserAgent_SMB_IOS,
		"ipad":        waWa6.ClientPayload_UserAgent_IPAD,
	}[v]
	if !ok {
		return "web"
	}
	if store.BaseClientPayload.UserAgent != nil {
		store.BaseClientPayload.UserAgent.Platform = p.Enum()
	}
	return v
}

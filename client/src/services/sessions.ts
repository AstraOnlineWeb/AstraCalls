import { apiGet, apiPost, apiPut, apiDelete } from "@/lib/api";
import { getClientId } from "@/lib/client-id";
import { apiUrl, getApiKey } from "@/lib/auth";
import type { SessionInfo } from "@/types/session";

export const listSessions = () =>
  apiGet<{ sessions: SessionInfo[] }>("/api/sessions").then(
    (r) => r.sessions ?? [],
  );

export const createSession = (name: string) =>
  apiPost<{ id: string }>("/api/sessions", { name });

export const deleteSession = (id: string) => apiDelete(`/api/sessions/${id}`);

export const renameSession = (id: string, name: string) =>
  apiPut<{ id: string; name: string }>(`/api/sessions/${id}/name`, { name });

const postVoid = async (path: string): Promise<void> => {
  const r = await fetch(apiUrl(path), {
    method: "POST",
    headers: {
      "X-Client-Id": getClientId(),
      "X-API-Key": getApiKey(),
      "Content-Type": "application/json",
    },
    body: "{}",
  });
  if (!r.ok) throw new Error(`${path} ${r.status}`);
};

export const logoutSession = (id: string) =>
  postVoid(`/api/sessions/${id}/logout`);

export const pairSession = (id: string) => postVoid(`/api/sessions/${id}/pair`);

// Pareamento por CÓDIGO (sem QR): envia o número (só dígitos, com DDI) e recebe
// o código de 8 caracteres que o dono digita no WhatsApp em
// Aparelhos conectados → Conectar com número de telefone.
export const pairSessionCode = (id: string, phone: string) =>
  apiPost<{ code: string }>(`/api/sessions/${id}/pair-code`, { phone });

export const submitPasskeyAssertion = (id: string, assertion: unknown) =>
  apiPost<{ ok: boolean }>(`/api/sessions/${id}/pair-passkey`, assertion);

export const setRecording = async (
  id: string,
  enabled: boolean,
): Promise<void> => {
  const r = await fetch(apiUrl(`/api/sessions/${id}/recording`), {
    method: "PUT",
    headers: {
      "X-Client-Id": getClientId(),
      "X-API-Key": getApiKey(),
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ enabled }),
  });
  if (!r.ok) throw new Error(`recording ${r.status}`);
};

export const getProxy = (id: string) =>
  apiGet<{ proxy: string; enabled: boolean }>(`/api/sessions/${id}/proxy`);

// Modelo 2 (SIP): registrar esta sessão num PBX externo.
export type SIPExtConfig = {
  /** Usuário de autenticação quando difere do ramal (3CX: Authentication ID). */
  authUser?: string;
  enabled: boolean;
  host: string;
  port: number;
  user: string;
  pass: string;
  dest: string;
  proxy?: string;
  // INVITE que chega no ramal: originate (disca no WhatsApp) | agent (agente de voz) | auto
  inboundMode?: "originate" | "agent" | "auto";
  agentAutoAnswer?: boolean;
  agentRingTimeoutSeconds?: number;
  status?: string;
  error?: string;
  advertise?: string;
};

export const getSIPExt = (id: string) =>
  apiGet<SIPExtConfig>(`/api/sessions/${id}/sip-ext`);

export const setSIPExt = (
  id: string,
  cfg: Omit<SIPExtConfig, "status" | "error" | "advertise">,
) => apiPost<{ status: string }>(`/api/sessions/${id}/sip-ext`, cfg);

// Opções da conta no WhatsApp (GET/PUT /options).
export type SessionOptions = { read_messages: boolean; always_online: boolean };

export const getOptions = (id: string) =>
  apiGet<SessionOptions>(`/api/sessions/${id}/options`);

export const setOptions = (id: string, opts: SessionOptions) =>
  apiPut<SessionOptions>(`/api/sessions/${id}/options`, opts);

export const setProxy = async (id: string, proxy: string): Promise<void> => {
  const r = await fetch(apiUrl(`/api/sessions/${id}/proxy`), {
    method: "PUT",
    headers: {
      "X-Client-Id": getClientId(),
      "X-API-Key": getApiKey(),
      "Content-Type": "application/json",
    },
    body: JSON.stringify({ proxy }),
  });
  if (!r.ok) {
    let msg = `proxy ${r.status}`;
    try {
      const j = await r.json();
      if (j?.error) msg = j.error;
    } catch {
      /* ignore */
    }
    throw new Error(msg);
  }
};

// Formulários nativos do app WhatsApp Business que a conta já enviou (GET /native-forms).
export type NativeFormInfo = {
  flowId: string;
  flowName?: string;
  formType?: string;
  body?: string;
  cta?: string;
  screen?: string;
  data?: Record<string, unknown>;
  fields?: string[];
  sentCount: number;
  lastSentAt?: number;
  responseCount: number;
  lastResponseAt?: number;
};

export const listNativeForms = (id: string) =>
  apiGet<{ forms: NativeFormInfo[]; count: number }>(
    `/api/sessions/${id}/native-forms`,
  );

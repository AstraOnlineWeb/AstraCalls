export type SessionState =
  | "connecting"
  | "qr"
  | "open"
  | "logged_out"
  | "pairing_code"
  | "passkey_request";

export type SessionInfo = {
  id: string;
  name: string;
  jid: string;
  lastJid: string;
  state: SessionState;
  paired: boolean;
  recording: boolean;
  sip_user?: string;
  sip_pass?: string;
  sip_url?: string;
  sip_ext_enabled?: boolean;
  sip_ext_host?: string;
  sip_ext_port?: number;
  sip_ext_user?: string;
  sip_ext_dest?: string;
  sip_ext_status?: string;
  sip_ext_error?: string;
  sip_ext_inbound_mode?: "originate" | "agent" | "auto";
  /** aparelhos conectados à conta além do celular (-1 = ainda não lido) */
  linkedDevices?: number;
  warnings?: SessionWarning[];
};

export type SessionWarning = {
  code: "devices_limit" | "age_checkpoint" | string;
  level: "info" | "warn" | "error";
  title: string;
  detail: string;
};

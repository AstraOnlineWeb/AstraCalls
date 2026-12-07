import { AlertTriangle, ShieldAlert, Smartphone } from "lucide-react";
import type { SessionInfo, SessionWarning } from "@/types/session";

const styles: Record<SessionWarning["level"], string> = {
  error: "border-red-300 bg-red-50 text-red-900 dark:border-red-900 dark:bg-red-950/40 dark:text-red-100",
  warn: "border-amber-300 bg-amber-50 text-amber-900 dark:border-amber-900 dark:bg-amber-950/40 dark:text-amber-100",
  info: "border-sky-300 bg-sky-50 text-sky-900 dark:border-sky-900 dark:bg-sky-950/40 dark:text-sky-100",
};

const icon = (w: SessionWarning) => {
  if (w.code === "devices_limit") return <Smartphone className="mt-0.5 h-5 w-5 shrink-0" />;
  if (w.code === "age_checkpoint") return <ShieldAlert className="mt-0.5 h-5 w-5 shrink-0" />;
  return <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0" />;
};

/** Avisos de saúde da conta (limite de aparelhos, confirmação de idade...). */
export const SessionWarnings = ({ session }: { session: SessionInfo }) => {
  const list = session.warnings ?? [];
  if (list.length === 0) return null;
  return (
    <div className="space-y-2">
      {list.map((w) => (
        <div key={w.code} role="alert" className={`flex gap-3 rounded-lg border p-3 ${styles[w.level] ?? styles.info}`}>
          {icon(w)}
          <div className="space-y-0.5">
            <div className="text-sm font-semibold">{w.title}</div>
            <div className="text-xs opacity-90">{w.detail}</div>
          </div>
        </div>
      ))}
    </div>
  );
};

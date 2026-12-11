import { useState } from "react";
import { Loader2, Plus, Trash2, KeyRound, Pencil } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";
import { ConfirmDialog } from "@/components/shared/ConfirmDialog";
import { NameDialog } from "@/components/shared/NameDialog";
import { setActiveSession, useSessions } from "@/stores/sessions";
import {
  createSession,
  deleteSession,
  renameSession,
} from "@/services/sessions";
import { EXTENSION_DOWNLOAD_URL } from "@/lib/passkey";
import { phoneFromJid } from "@/utils/format";
import { useVersion } from "@/hooks/useVersion";
import type { SessionInfo, SessionState } from "@/types/session";

const dotClass: Record<SessionState, string> = {
  open: "bg-primary",
  qr: "bg-amber-500",
  connecting: "bg-muted-foreground/50",
  logged_out: "bg-destructive",
  pairing_code: "bg-amber-500",
  passkey_request: "bg-sky-400",
};

export const Sidebar = ({ onNavigate }: { onNavigate?: () => void }) => {
  const sessions = useSessions((s) => s.sessions);
  const activeId = useSessions((s) => s.activeId);
  const [creating, setCreating] = useState(false);
  const [toDelete, setToDelete] = useState<SessionInfo | null>(null);
  const [askName, setAskName] = useState(false);
  const [toRename, setToRename] = useState<SessionInfo | null>(null);
  const { label: version, commit } = useVersion();

  const onNew = async (name: string) => {
    setCreating(true);
    try {
      const { id } = await createSession(name);
      setActiveSession(id);
      onNavigate?.();
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setCreating(false);
    }
  };

  const rename = async (id: string, name: string) => {
    try {
      await renameSession(id, name);
    } catch (e) {
      toast.error((e as Error).message);
    }
  };

  const remove = async (id: string) => {
    try {
      await deleteSession(id);
    } catch (e) {
      toast.error((e as Error).message);
    }
  };

  return (
    <div className="flex h-full flex-col gap-1 p-3">
      <div className="flex items-center gap-2 px-2 pb-3 pt-1">
        <span className="inline-flex dark:rounded-lg dark:bg-white dark:px-2 dark:py-1.5">
          <img
            src="/logoCalls.png"
            alt="AstraCalls"
            className="h-7 w-auto select-none"
            draggable={false}
          />
        </span>
        {version && (
          <span
            className="font-mono text-[0.6rem] leading-none text-muted-foreground"
            title={commit ? `commit ${commit}` : "Versão rodando"}
          >
            {version}
          </span>
        )}
      </div>
      <Button
        className="w-full"
        onClick={() => setAskName(true)}
        disabled={creating}
      >
        {creating ? (
          <Loader2 className="h-4 w-4 animate-spin" />
        ) : (
          <Plus className="h-4 w-4" />
        )}
        Nova conta
      </Button>
      <p className="px-3 pb-1 pt-4 text-[0.68rem] font-semibold uppercase tracking-wider text-muted-foreground">
        Contas
      </p>
      <div className="flex-1 space-y-1 overflow-y-auto pr-0.5">
        {sessions.map((s) => (
          <div
            key={s.id}
            role="button"
            tabIndex={0}
            onClick={() => {
              setActiveSession(s.id);
              onNavigate?.();
            }}
            className={cn(
              "group flex cursor-pointer items-center gap-2.5 rounded-xl px-3 py-2.5 text-sm transition-colors",
              s.id === activeId
                ? "bg-accent font-medium text-accent-foreground"
                : "text-foreground/70 hover:bg-muted",
            )}
          >
            <span
              className={cn(
                "h-2.5 w-2.5 shrink-0 rounded-full ring-2 ring-card",
                dotClass[s.state],
              )}
            />
            <div className="min-w-0 flex-1">
              <p className="truncate font-medium">{s.name}</p>
              {phoneFromJid(s.jid) ? (
                <p className="truncate text-xs text-muted-foreground">
                  {phoneFromJid(s.jid)}
                </p>
              ) : phoneFromJid(s.lastJid) ? (
                <p className="truncate text-xs text-muted-foreground">
                  {phoneFromJid(s.lastJid)}
                </p>
              ) : null}
            </div>
            <button
              onClick={(e) => {
                e.stopPropagation();
                setToRename(s);
              }}
              className="text-muted-foreground opacity-0 transition-opacity hover:text-foreground group-hover:opacity-100"
              aria-label={`Renomear ${s.name}`}
            >
              <Pencil className="h-4 w-4" />
            </button>
            <button
              onClick={(e) => {
                e.stopPropagation();
                setToDelete(s);
              }}
              className="text-muted-foreground opacity-0 transition-opacity hover:text-destructive group-hover:opacity-100"
              aria-label={`Excluir ${s.name}`}
            >
              <Trash2 className="h-4 w-4" />
            </button>
          </div>
        ))}
        {sessions.length === 0 && (
          <p className="px-3 py-2 text-sm text-muted-foreground">
            Nenhuma conta ainda.
          </p>
        )}
      </div>

      <a
        href={EXTENSION_DOWNLOAD_URL}
        download
        className="mt-1 flex items-center gap-2 rounded-xl px-3 py-2 text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
        title="Necessária apenas para conectar contas protegidas por passkey"
      >
        <KeyRound className="h-3.5 w-3.5 shrink-0" />
        Extensão Passkey (.zip)
      </a>

      <NameDialog
        open={askName}
        onOpenChange={setAskName}
        title="Nova conta"
        description="Dê um nome para identificar este número no painel."
        initialValue="WhatsApp"
        confirmLabel="Criar"
        onConfirm={(name) => void onNew(name)}
      />

      <NameDialog
        open={!!toRename}
        onOpenChange={(o) => !o && setToRename(null)}
        title="Renomear conta"
        initialValue={toRename?.name ?? ""}
        onConfirm={(name) => {
          if (toRename) void rename(toRename.id, name);
        }}
      />

      <ConfirmDialog
        open={!!toDelete}
        onOpenChange={(o) => !o && setToDelete(null)}
        title="Excluir conta?"
        description={
          toDelete
            ? `${toDelete.name} será desconectada e removida.`
            : undefined
        }
        confirmLabel="Excluir"
        destructive
        onConfirm={() => {
          if (toDelete) void remove(toDelete.id);
        }}
      />
    </div>
  );
};

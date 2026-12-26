"use client";
import { Dialog } from "@/components/ui/Dialog";

export function ConfirmModal({
  open,
  title,
  message,
  confirmLabel = "Confirm",
  danger = false,
  busy = false,
  error,
  onTop = false,
  onConfirm,
  onCancel,
}: {
  open: boolean;
  title: string;
  message: string;
  confirmLabel?: string;
  danger?: boolean;
  busy?: boolean;
  error?: string | null;
  // above every other dialog: a question that interrupts one
  onTop?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  if (!open) return null;

  return (
    <Dialog
      onClose={busy ? undefined : onCancel}
      className={`fixed inset-0 ${onTop ? "z-[70]" : "z-50"} flex items-center justify-center bg-black/60 p-4`}
    >
      <div className="w-full max-w-sm rounded-xl border border-border bg-surface p-5">
        <div data-dialog-title className="text-sm font-semibold">
          {title}
        </div>
        <div className="mt-2 text-sm text-text-muted">{message}</div>
        {error && (
          <div className="mt-3 rounded-lg border border-err/30 bg-surface-2 p-3 text-xs text-err">
            {error}
          </div>
        )}
        <div className="mt-5 flex justify-end gap-2.5">
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="rounded-lg border border-border bg-surface-2 px-3.5 py-2 text-[12.5px] disabled:opacity-60"
          >
            Cancel
          </button>
          <button
            type="button"
            onClick={onConfirm}
            disabled={busy}
            className={`rounded-lg px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60 ${
              danger ? "bg-err" : "bg-accent"
            }`}
          >
            {busy ? "Working…" : confirmLabel}
          </button>
        </div>
      </div>
    </Dialog>
  );
}

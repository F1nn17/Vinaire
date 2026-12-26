"use client";

import { useState } from "react";
import type { DryRunResult } from "@/lib/api/resources";
import { YamlDiff } from "./YamlEditor";
import { Dialog } from "@/components/ui/Dialog";
import { ConfirmModal } from "@/components/ui/ConfirmModal";
import { scaleDownMessage } from "@/components/workloads/scaleDownMessage";
import { ClaimDeletionConfirm } from "@/components/workloads/ClaimDeletionConfirm";
import type { ClaimDeletion } from "@/lib/api/claims";
import { t } from "@/lib/i18n/translate";
import { claimDeletingScaleDown } from "./claimDeletingScaleDown";

export function ApplyPreviewModal({
  result,
  mode,
  busy,
  error,
  claims = null,
  onDeclineClaims,
  onConfirm,
  onCancel,
}: {
  result: DryRunResult;
  mode: "create" | "update";
  busy: boolean;
  error: string | null;
  // what the server refused to do without a yes
  claims?: ClaimDeletion | null;
  onDeclineClaims?: () => void;
  onConfirm: (confirmClaimDeletion?: boolean) => void;
  onCancel: () => void;
}) {
  const unchanged = mode === "update" && result.before === result.after;
  const target = `${result.kind} ${result.namespace ? `${result.namespace}/` : ""}${result.name}`;
  // An edit that lowers a StatefulSet's replicas can delete volume claims: it is
  // asked about like the Scale button, before anything is written.
  const claimsTarget =
    mode === "update" ? claimDeletingScaleDown(result) : null;
  const [asking, setAsking] = useState(false);

  if (asking && claimsTarget !== null)
    return (
      <ConfirmModal
        open
        title={t("Scale to {n}?", { n: claimsTarget })}
        message={scaleDownMessage(
          "StatefulSet",
          "deleted",
          result.name,
          claimsTarget,
        )}
        confirmLabel={t("Scale to {n}", { n: claimsTarget })}
        danger
        onConfirm={() => {
          setAsking(false);
          onConfirm(true);
        }}
        onCancel={() => setAsking(false)}
      />
    );

  if (claims)
    return (
      <ClaimDeletionConfirm
        claims={claims}
        confirmLabel="Confirm apply"
        onConfirm={() => onConfirm(true)}
        onCancel={() => onDeclineClaims?.()}
      />
    );

  return (
    <Dialog
      onClose={busy ? undefined : onCancel}
      className="fixed inset-0 z-[60] flex items-center justify-center bg-black/60 p-4"
    >
      <div className="flex w-full max-w-4xl flex-col rounded-xl border border-border bg-surface p-5">
        <div data-dialog-title className="text-sm font-semibold">
          {mode === "create" ? "Review new resource" : "Review changes"}
        </div>
        <div className="mt-1 font-mono text-xs text-text-muted">{target}</div>
        <div className="mt-1 text-xs text-text-faint">
          Validated by the cluster (dry-run) — nothing has been applied yet.
          Server-managed fields are hidden from the diff.
        </div>

        <div className="mt-3 overflow-hidden rounded-lg border border-border">
          {unchanged ? (
            <div className="p-6 text-sm text-text-muted">
              No differences — the manifest matches what&apos;s on the cluster.
            </div>
          ) : (
            <YamlDiff
              before={result.before}
              after={result.after}
              height="420px"
            />
          )}
        </div>

        {error && (
          <div className="mt-3 rounded-lg border border-err/30 bg-surface-2 p-3 text-xs text-err">
            {error}
          </div>
        )}

        <div className="mt-4 flex justify-end gap-2.5">
          <button
            type="button"
            onClick={onCancel}
            disabled={busy}
            className="rounded-lg border border-border bg-surface-2 px-3.5 py-2 text-[12.5px] disabled:opacity-60"
          >
            Back to editor
          </button>
          <button
            type="button"
            onClick={
              claimsTarget === null ? () => onConfirm() : () => setAsking(true)
            }
            disabled={busy || unchanged}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
          >
            {busy
              ? "Applying…"
              : mode === "create"
                ? "Create"
                : "Confirm apply"}
          </button>
        </div>
      </div>
    </Dialog>
  );
}

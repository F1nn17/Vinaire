"use client";

import { useState } from "react";
import { t } from "@/lib/i18n/translate";
import { measurePVC, type PVCUsage } from "@/lib/api/storage";
import { friendlyErrorMessage } from "@/lib/api/errors";

// How full the claim is, when asked for: the kubelet doesn't say for local-path and similar storage, so
// Vinaire runs `du` in a pod that mounts the claim (the owner's decision of 2026-12-23). Never on its own.
export function MeasureUsage({
  namespace,
  name,
}: {
  namespace: string;
  name: string;
}) {
  const [busy, setBusy] = useState(false);
  const [usage, setUsage] = useState<PVCUsage | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function measure() {
    setBusy(true);
    setError(null);
    try {
      setUsage(await measurePVC(namespace, name));
    } catch (e) {
      setUsage(null);
      setError(t(friendlyErrorMessage(e)));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="mt-4 border-t border-border pt-4">
      <div className="flex items-center justify-between gap-3">
        <span className="text-xs text-text-muted">{t("Used space")}</span>
        <button
          type="button"
          onClick={measure}
          disabled={busy}
          className="rounded-md border border-border bg-surface-2 px-2.5 py-1 text-xs hover:bg-surface disabled:opacity-60"
        >
          {busy ? t("Measuring…") : t("Measure")}
        </button>
      </div>
      {usage && (
        <div className="mt-2.5 flex flex-col gap-1.5">
          <span className="font-mono text-xs">
            {usage.used}
            {usage.capacity && ` / ${usage.capacity} · ${usage.pct}%`}
          </span>
          {usage.capacity && (
            <div className="h-1.5 overflow-hidden rounded bg-surface-2">
              <div
                className={`h-full motion-safe:transition-[width] motion-safe:duration-700 ${usage.pct >= 90 ? "bg-err" : usage.pct >= 75 ? "bg-warn" : "bg-ok"}`}
                style={{ width: `${Math.min(usage.pct, 100)}%` }}
              />
            </div>
          )}
          {usage.partial && (
            <span className="text-xs text-warn">
              {t("Some files could not be read, so the real figure is higher.")}
            </span>
          )}
          {usage.subPathOnly && (
            <span className="text-xs text-warn">
              {t(
                "Only a part of the volume is mounted, and only it was counted.",
              )}
            </span>
          )}
        </div>
      )}
      {error && <div className="mt-2 text-xs text-err">{error}</div>}
      <div className="mt-2 text-[11px] text-text-faint">
        {t(
          "Runs du in a pod that mounts the claim, as you; it needs the right to exec into pods and is audited. Slow on large volumes. The requested size is not necessarily enforced.",
        )}
      </div>
    </div>
  );
}

"use client";

import { ClaimDeletionConfirm } from "@/components/workloads/ClaimDeletionConfirm";
import { claimDeletionOf, type ClaimDeletion } from "@/lib/api/claims";
import { t } from "@/lib/i18n/translate";
import { useState } from "react";
import { apiFetch } from "@/lib/api/http";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { getReleaseValues, upgradeRelease } from "@/lib/api/catalog";
import {
  applySettings,
  readSettings,
  volumeChangeError,
  type StackProfile,
  type StackSettings,
} from "@/lib/metricsSettings";
import { type PlanStep } from "@/lib/api/metricsStack";
import { input } from "./styles";

// A Helm upgrade of the release Vinaire installed, with its own values edited in
// place — so what the user changed by hand and the volume are kept.
export function StackSettingsPanel({
  namespace,
  release,
  profile,
  hasAlertmanager,
  volume,
  onSaved,
}: {
  namespace: string;
  release: string;
  profile: StackProfile;
  hasAlertmanager: boolean;
  volume?: {
    name: string;
    size: string;
    storageClass?: string;
    expandable: boolean;
  };
  onSaved: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [values, setValues] = useState<string | null>(null);
  const [form, setForm] = useState<StackSettings | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);

  async function begin() {
    setOpen(true);
    setError(null);
    setDone(false);
    try {
      const v = await getReleaseValues(namespace, release);
      setValues(v);
      setForm(readSettings(v, profile));
    } catch (err) {
      setError(friendlyErrorMessage(err));
    }
  }

  const [claims, setClaims] = useState<ClaimDeletion | null>(null);

  async function save(confirmed = false) {
    if (!form || values === null) return;
    setClaims(null);
    setBusy(true);
    setError(null);
    try {
      const sizeProblem = volume
        ? volumeChangeError(volume.size, form.volumeSize)
        : null;
      if (sizeProblem) throw new Error(sizeProblem);
      const next = applySettings(values, profile, form);
      // the chart and its pinned version come from the plan, not from the browser
      const q = new URLSearchParams({ profile, namespace });
      const plan = await apiFetch<{ steps: PlanStep[] }>(
        `/api/v1/metrics/plan?${q.toString()}`,
      );
      const step = plan.steps[0];
      await upgradeRelease(namespace, release, {
        repo: step.repo,
        chart: step.chart,
        version: step.version,
        values: next,
        wait: true,
        ...(confirmed && { confirmClaimDeletion: true }),
      });
      setDone(true);
      setOpen(false);
      onSaved();
    } catch (err) {
      const refused = claimDeletionOf(err);
      if (refused) setClaims(refused);
      else
        setError(
          err instanceof Error ? err.message : friendlyErrorMessage(err),
        );
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="max-w-3xl rounded-[10px] border border-border bg-surface p-5">
      <div className="flex items-center justify-between">
        <div className="text-[13px] font-semibold">Settings</div>
        {!open && (
          <button
            type="button"
            onClick={() => void begin()}
            className="rounded-lg border border-border px-3 py-1.5 text-xs hover:border-accent"
          >
            Change…
          </button>
        )}
      </div>
      <ClaimDeletionConfirm
        claims={claims}
        confirmLabel={t("Upgrade and delete the claims")}
        onConfirm={() => void save(true)}
        onCancel={() => setClaims(null)}
      />
      {done && (
        <div className="mt-2 text-xs text-ok">
          Saved — the stack is being updated.
        </div>
      )}
      {open && (
        <div className="mt-3 flex flex-col gap-3">
          {form ? (
            <>
              <div className="grid grid-cols-2 gap-3">
                <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                  Keep metrics for (days)
                  <input
                    aria-label="Retention days"
                    type="number"
                    min={1}
                    max={365}
                    value={form.retentionDays}
                    onChange={(e) =>
                      setForm({
                        ...form,
                        retentionDays: Number(e.target.value) || 7,
                      })
                    }
                    className={input}
                  />
                </label>
                <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                  Run only on nodes labelled (key=value, optional)
                  <input
                    aria-label="Node selector"
                    value={form.nodeSelector}
                    onChange={(e) =>
                      setForm({ ...form, nodeSelector: e.target.value })
                    }
                    className={input}
                  />
                </label>
              </div>
              {volume && form.volumeSize !== "" && (
                <div className="flex flex-col gap-1.5">
                  <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                    Volume size (now {volume.size}
                    {volume.storageClass ? `, ${volume.storageClass}` : ""}) —
                    it can only grow
                    <input
                      aria-label="Volume size"
                      value={form.volumeSize}
                      disabled={!volume.expandable}
                      onChange={(e) =>
                        setForm({ ...form, volumeSize: e.target.value.trim() })
                      }
                      className={`${input} disabled:opacity-50`}
                    />
                  </label>
                  {!volume.expandable && (
                    <div className="text-[11px] text-warn">
                      This volume&apos;s storage class doesn&apos;t allow
                      growing a claim in place, so the size can&apos;t be
                      changed here.
                    </div>
                  )}
                </div>
              )}
              {profile === "standard" && (
                <label className="flex items-center gap-2 text-xs text-text-muted">
                  <input
                    type="checkbox"
                    checked={form.alertmanager}
                    onChange={(e) =>
                      setForm({ ...form, alertmanager: e.target.checked })
                    }
                  />
                  Alertmanager{hasAlertmanager ? "" : " (not installed yet)"}
                </label>
              )}
              <div className="text-[11px] text-text-faint">
                This upgrades the Helm release with your own settings kept; the
                volume isn&apos;t touched. It runs as you.
              </div>
            </>
          ) : (
            !error && <div className="text-xs text-text-faint">Loading…</div>
          )}
          {error && <div className="text-xs text-err">{error}</div>}
          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={() => setOpen(false)}
              className="rounded-lg border border-border px-3 py-1.5 text-xs"
            >
              Cancel
            </button>
            <button
              type="button"
              disabled={!form || busy}
              onClick={() => void save()}
              className="rounded-lg bg-accent px-4 py-1.5 text-[12.5px] font-semibold text-white disabled:opacity-50"
            >
              {busy ? "Saving…" : "Save"}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

"use client";

import { useState } from "react";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { tm } from "@/lib/i18n/messages";
import { useClaimGuard } from "@/components/workloads/useClaimGuard";
import { uninstallRelease } from "@/lib/api/catalog";
import { useMetricsStatus } from "@/lib/api/metricsStack";
import { ListSkeleton } from "@/components/ui/Skeleton";
import { TypeToConfirmModal } from "@/components/ui/TypeToConfirmModal";
import { Installer } from "./Installer";
import { StackSettingsPanel } from "./StackSettingsPanel";

const stateText: Record<string, { label: string; tone: string; help: string }> =
  {
    none: {
      label: "Not installed",
      tone: "text-warn",
      help: "There is no metrics system in this cluster, so the CPU / memory / network charts have nothing to draw. One click installs Prometheus.",
    },
    "metrics-server-only": {
      label: "metrics-server only",
      tone: "text-warn",
      help: "metrics-server gives the current CPU and memory values, but there is no history and no network or disk charts. Install Prometheus for those.",
    },
    partial: {
      label: "Prometheus found, exporters missing",
      tone: "text-warn",
      help: "A Prometheus is running, but an exporter the charts need is missing. Install it from the Marketplace (kube-state-metrics, node-exporter).",
    },
    "prometheus-ready": {
      label: "Ready",
      tone: "text-ok",
      help: "Prometheus with its exporters is running. Open a pod, deployment or node → Metrics.",
    },
    configured: {
      label: "Using PROMETHEUS_URL",
      tone: "text-ok",
      help: "This Vinaire was configured with a Prometheus address by its operator, and uses that.",
    },
  };

export default function MetricsStackPage() {
  const [installing, setInstalling] = useState(false);
  // Once an install has started the installer stays on screen: the moment Prometheus's
  // Service exists the cluster status stops being "none", which must not tear the
  // running install (and its progress) out from under the user.
  const [session, setSession] = useState(false);
  const {
    data: status,
    error,
    isLoading,
    mutate,
  } = useMetricsStatus(installing);
  const [removing, setRemoving] = useState<string[] | null>(null);
  const [removeError, setRemoveError] = useState<string | null>(null);
  const [removeBusy, setRemoveBusy] = useState(false);
  const { guard, claimDialog } = useClaimGuard();

  async function remove(releases: string[]) {
    if (!status?.prometheus) return;
    setRemoveBusy(true);
    setRemoveError(null);
    try {
      for (const r of releases) {
        const ns = status.prometheus.namespace;
        const done = await guard("Remove", (yes) =>
          (yes ? uninstallRelease(ns, r, true) : uninstallRelease(ns, r)).catch(
            (e) => {
              // a release that's already gone isn't a failure
              if (!/not found/i.test(String(e?.message))) throw e;
            },
          ),
        );
        if (!done) return;
      }
      setRemoving(null);
      await mutate();
    } catch (err) {
      setRemoveError(friendlyErrorMessage(err));
    } finally {
      setRemoveBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-[18px] px-8 py-7">
      <div>
        <div className="text-[15px] font-semibold">Metrics stack</div>
        <div className="mt-1 max-w-3xl text-xs text-text-muted">
          Current CPU and memory values come from metrics-server (built into
          k3s). <b>History and charts</b> need Prometheus, which scrapes the
          nodes and pods and keeps the numbers. Installing runs as <i>you</i> —
          the same Helm install as the Marketplace, so your permissions decide
          and you see what&apos;s missing before it starts.
        </div>
      </div>

      {error ? (
        <div className="text-sm text-err">
          Failed to check the cluster: {friendlyErrorMessage(error)}
        </div>
      ) : isLoading || !status ? (
        <ListSkeleton rows={3} />
      ) : (
        <>
          <div className="max-w-3xl rounded-[10px] border border-border bg-surface p-5">
            <div className="flex items-center justify-between gap-3">
              <div
                className={`text-[13px] font-semibold ${stateText[status.state].tone}`}
              >
                {stateText[status.state].label}
              </div>
              {(status.state === "prometheus-ready" ||
                status.state === "partial") && (
                <span
                  className={`text-xs ${status.flowing ? "text-ok" : "text-warn"}`}
                >
                  {status.flowing
                    ? "● metrics are arriving"
                    : "○ no metrics yet"}
                </span>
              )}
            </div>
            <div className="mt-1.5 text-xs text-text-muted">
              {stateText[status.state].help}
            </div>
            {status.prometheus && (
              <div className="mt-3 flex flex-col gap-1 font-mono text-[11px] text-text-muted">
                <div>
                  Prometheus: {status.prometheus.namespace}/
                  {status.prometheus.service}:{status.prometheus.port}
                </div>
                <div>
                  metrics-server: {status.metricsServer ? "yes" : "no"} ·
                  kube-state-metrics: {status.kubeStateMetrics ? "yes" : "no"} ·
                  node-exporter: {status.nodeExporter ? "yes" : "no"}
                </div>
              </div>
            )}
            {status.state === "none" && status.operatorFound && (
              <div className="mt-2 text-xs text-warn">
                prometheus-operator&apos;s CRDs are installed here — a
                Prometheus may be managed by the operator without being found by
                name.
              </div>
            )}
            {status.detail && (
              <div className="mt-2 text-xs text-warn">{tm(status.detail)}</div>
            )}
            {status.managedByVinaire && (
              <div className="mt-4">
                <button
                  type="button"
                  onClick={() => {
                    setRemoveError(null);
                    setRemoving([status.release ?? "prometheus"]);
                  }}
                  className="rounded-lg border border-border px-3 py-1.5 text-xs text-err hover:border-err"
                >
                  Remove the metrics stack
                </button>
                <span className="ml-3 text-[11px] text-text-faint">
                  Uninstalls Prometheus and its exporters; the stored metrics go
                  with its volume.
                </span>
              </div>
            )}
          </div>

          {status.managedByVinaire &&
            status.prometheus &&
            status.release &&
            status.profile && (
              <StackSettingsPanel
                namespace={status.prometheus.namespace}
                release={status.release}
                profile={status.profile}
                hasAlertmanager={!!status.alertmanager}
                volume={status.volume}
                onSaved={() => void mutate()}
              />
            )}

          {(status.state === "none" ||
            status.state === "metrics-server-only" ||
            session) && (
            <Installer
              metricsServer={status.metricsServer}
              onRunning={(v) => {
                if (v) setSession(true);
                setInstalling(v);
              }}
              onFinished={() => void mutate()}
            />
          )}
        </>
      )}

      {claimDialog}
      {removing && status?.prometheus && (
        <TypeToConfirmModal
          title="Remove the metrics stack?"
          message={`This uninstalls Prometheus, kube-state-metrics and node-exporter from "${status.prometheus.namespace}". Stored metrics are deleted with the volume, and the charts stop working until you install it again.`}
          expected="remove metrics"
          confirmLabel="Remove"
          busy={removeBusy}
          error={removeError}
          onConfirm={() => void remove(removing)}
          onCancel={() => setRemoving(null)}
        />
      )}
    </div>
  );
}

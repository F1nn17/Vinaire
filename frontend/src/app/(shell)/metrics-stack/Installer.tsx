"use client";

import Link from "next/link";
import { useRef, useState } from "react";
import useSWR from "swr";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { tm } from "@/lib/i18n/messages";
import {
  cancelInstallJob,
  getInstallJob,
  startInstallJob,
  type InstallPod,
  type InstallJob,
} from "@/lib/api/catalog";
import { validSelector } from "@/lib/metricsSettings";
import {
  useMetricsPlan,
  type MetricsOptions,
  type MetricsProfile,
  type PlanStep,
} from "@/lib/api/metricsStack";
import { InstallProgress } from "@/components/marketplace/InstallProgress";
import { PermissionsCheck } from "@/components/marketplace/PermissionsCheck";
import { input } from "./styles";

export type Run = { step: PlanStep; jobId: string };

export const profiles: {
  id: MetricsProfile;
  title: string;
  help: string;
  needs: string;
}[] = [
  {
    id: "standard",
    title: "Standard",
    help: "Prometheus with kube-state-metrics and node-exporter: current values, history, and the network and disk charts. The sensible default.",
    needs: "about 0.2 CPU and 0.5–1.5 GiB of memory, a 10 Gi volume",
  },
  {
    id: "full",
    title: "Full",
    help: "kube-prometheus-stack: the operator, Prometheus, Alertmanager, the exporters and the default alert rules. For clusters that already work with Prometheus rules.",
    needs:
      "about 0.5 CPU and 1–3 GiB of memory, a volume, and cluster-wide CRDs",
  },
  {
    id: "lite",
    title: "Lite",
    help: "Only metrics-server: the current CPU and memory of nodes and pods. No history, no network or disk charts.",
    needs: "about 0.05 CPU and 64–200 MiB of memory, no volume",
  },
];

export function Installer({
  metricsServer,
  onRunning,
  onFinished,
}: {
  metricsServer: boolean;
  onRunning: (v: boolean) => void;
  onFinished: () => void;
}) {
  const [opts, setOpts] = useState<MetricsOptions>({
    profile: "standard",
    nodeSelector: "",
    alertmanager: false,
    namespace: "monitoring",
    retentionDays: 7,
    storageSize: "10Gi",
    storageClass: "",
  });
  const [noVolume, setNoVolume] = useState(false);
  const effective: MetricsOptions = {
    ...opts,
    storageSize: noVolume ? "none" : opts.storageSize,
  };
  const {
    data: plan,
    error: planError,
    isLoading,
  } = useMetricsPlan(effective, true);

  const [run, setRun] = useState<Run | null>(null);
  const [doneSteps, setDoneSteps] = useState<string[]>([]);
  const [startError, setStartError] = useState<string | null>(null);
  const [failed, setFailed] = useState<InstallJob | null>(null);
  const [finished, setFinished] = useState(false);

  async function begin(step: PlanStep) {
    setStartError(null);
    setFailed(null);
    try {
      const id = await startInstallJob({
        repo: step.repo,
        chart: step.chart,
        version: step.version,
        namespace: step.namespace,
        release: step.release,
        values: step.values,
        createNamespace: step.createNamespace,
        wait: step.wait,
      });
      setRun({ step, jobId: id });
      onRunning(true);
    } catch (err) {
      setStartError(friendlyErrorMessage(err));
      onRunning(false);
    }
  }

  // Advance when a step ends. Done in the poll's callback (not an effect): it runs
  // when new data arrives, once per job.
  const handled = useRef("");
  function onPoll(d: { job: InstallJob }) {
    if (!run || !plan || handled.current === run.jobId) return;
    const stage = d.job.stage;
    if (stage === "done") {
      handled.current = run.jobId;
      const next =
        plan.steps[
          plan.steps.findIndex((s) => s.release === run.step.release) + 1
        ];
      setDoneSteps((list) =>
        list.includes(run.step.release) ? list : [...list, run.step.release],
      );
      if (next) {
        void begin(next);
      } else {
        setRun(null);
        setFinished(true);
        onRunning(false);
        onFinished();
      }
    } else if (stage === "failed" || stage === "cancelled") {
      handled.current = run.jobId;
      setFailed(d.job);
      setRun(null);
      onRunning(false);
    }
  }

  const { data: progress } = useSWR(
    run ? ["metrics-job", run.jobId] : null,
    () => getInstallJob(run!.jobId),
    {
      refreshInterval: (d) =>
        d && ["done", "failed", "cancelled"].includes(d.job.stage) ? 0 : 700,
      revalidateOnFocus: false,
      onSuccess: onPoll,
    },
  );
  const job = progress?.job;

  if (finished) {
    return (
      <div className="max-w-3xl rounded-[10px] border border-ok/40 bg-surface p-5 text-sm">
        <div className="font-semibold text-ok">Installed.</div>
        <div className="mt-1 text-xs text-text-muted">
          Prometheus, kube-state-metrics and node-exporter are running. Charts
          appear after the first scrape — a minute or two. Then open a pod,
          deployment or node →{" "}
          <Link href="/workloads" className="text-accent-text underline">
            Metrics
          </Link>
          .
        </div>
      </div>
    );
  }

  if (run) {
    return (
      <div className="flex max-w-3xl flex-col gap-3">
        <div className="text-xs text-text-muted">
          Step {doneSteps.length + 1} of {plan?.steps.length ?? 2}:{" "}
          <b>{run.step.title}</b>
        </div>
        {job ? (
          <InstallProgress
            job={job}
            pods={progress?.pods as InstallPod[] | undefined}
            onCancel={() => void cancelInstallJob(run.jobId)}
          />
        ) : (
          <div className="text-xs text-text-faint">Starting…</div>
        )}
      </div>
    );
  }

  return (
    <div className="flex max-w-3xl flex-col gap-4 rounded-[10px] border border-border bg-surface p-5">
      <div className="text-[13px] font-semibold">Install the metrics stack</div>
      <div
        className="grid grid-cols-3 gap-3"
        role="radiogroup"
        aria-label="Profile"
      >
        {profiles
          .filter((p) => p.id !== "lite" || !metricsServer)
          .map((p) => (
            <button
              key={p.id}
              type="button"
              role="radio"
              aria-checked={opts.profile === p.id}
              onClick={() =>
                setOpts({
                  ...opts,
                  profile: p.id,
                  namespace: p.id === "lite" ? "kube-system" : "monitoring",
                })
              }
              className={`flex flex-col gap-1 rounded-lg border p-3 text-left ${
                opts.profile === p.id
                  ? "border-accent bg-surface-2"
                  : "border-border hover:border-text-faint"
              }`}
            >
              <span className="text-[12.5px] font-semibold">{p.title}</span>
              <span className="text-[11px] text-text-muted">{p.help}</span>
              <span className="text-[11px] text-text-faint">
                Needs {p.needs}
              </span>
            </button>
          ))}
      </div>
      <div className="grid grid-cols-2 gap-3">
        <label className="flex flex-col gap-1.5 text-xs text-text-muted">
          Namespace
          <input
            aria-label="Namespace"
            value={opts.namespace}
            onChange={(e) => setOpts({ ...opts, namespace: e.target.value })}
            className={input}
          />
        </label>
        {opts.profile !== "lite" && (
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            Keep metrics for (days)
            <input
              aria-label="Retention days"
              type="number"
              min={1}
              max={365}
              value={opts.retentionDays}
              onChange={(e) =>
                setOpts({ ...opts, retentionDays: Number(e.target.value) || 7 })
              }
              className={input}
            />
          </label>
        )}
        <label className="flex flex-col gap-1.5 text-xs text-text-muted">
          Run only on nodes labelled (key=value, optional)
          <input
            aria-label="Node selector"
            placeholder="disktype=ssd"
            value={opts.nodeSelector}
            onChange={(e) => setOpts({ ...opts, nodeSelector: e.target.value })}
            className={input}
          />
        </label>
        {opts.profile !== "lite" && (
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            Volume size
            <input
              aria-label="Volume size"
              value={opts.storageSize}
              disabled={noVolume}
              onChange={(e) =>
                setOpts({ ...opts, storageSize: e.target.value })
              }
              className={`${input} disabled:opacity-50`}
            />
          </label>
        )}
        {opts.profile !== "lite" && (
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            Storage class (empty = the cluster default)
            <input
              aria-label="Storage class"
              value={opts.storageClass}
              disabled={noVolume}
              onChange={(e) =>
                setOpts({ ...opts, storageClass: e.target.value })
              }
              className={`${input} disabled:opacity-50`}
            />
          </label>
        )}
      </div>
      {opts.profile === "standard" && (
        <label className="flex items-center gap-2 text-xs text-text-muted">
          <input
            type="checkbox"
            checked={opts.alertmanager}
            onChange={(e) =>
              setOpts({ ...opts, alertmanager: e.target.checked })
            }
          />
          Also install Alertmanager — its alerts feed the bell in the top bar
        </label>
      )}
      {opts.profile !== "lite" && (
        <label className="flex items-center gap-2 text-xs text-text-muted">
          <input
            type="checkbox"
            checked={noVolume}
            onChange={(e) => setNoVolume(e.target.checked)}
          />
          No volume — metrics history is lost whenever Prometheus&apos;s pod
          restarts
        </label>
      )}

      {planError ? (
        <div className="text-xs text-err">
          {friendlyErrorMessage(planError)}
        </div>
      ) : isLoading && !plan ? (
        <div className="text-xs text-text-faint">Checking the cluster…</div>
      ) : plan ? (
        <>
          <ul className="list-disc pl-5 text-xs text-text-muted">
            {plan.steps.map((s) => (
              <li key={s.release}>
                {tm(s.title)}{" "}
                <span className="font-mono text-text-faint">
                  ({s.chart} {s.version})
                </span>
              </li>
            ))}
          </ul>
          {plan.warnings.map((w) => (
            <div
              key={w}
              className="rounded-lg border border-warn/40 bg-surface-2 p-3 text-xs text-warn"
            >
              {tm(w)}
            </div>
          ))}
          {plan.notes.map((n) => (
            <div key={n} className="text-[11px] text-text-faint">
              {tm(n)}
            </div>
          ))}
        </>
      ) : null}

      {startError && <div className="text-xs text-err">{startError}</div>}
      {failed && (
        <div className="flex flex-col gap-2">
          {failed.missing && failed.missing.length > 0 ? (
            <PermissionsCheck
              checking={false}
              missing={failed.missing}
              unchecked={failed.unchecked}
            />
          ) : (
            <div className="whitespace-pre-wrap rounded-lg border border-err/30 bg-surface-2 p-3 text-xs text-err">
              {failed.stage === "cancelled" ? "Cancelled." : failed.error}
            </div>
          )}
        </div>
      )}
      <div className="flex justify-end">
        <button
          type="button"
          disabled={
            !plan ||
            !validSelector(opts.nodeSelector) ||
            plan.warnings.some(
              (w) =>
                w.includes("already running") || w.includes("don't install it"),
            )
          }
          onClick={() => plan && void begin(plan.steps[0])}
          className="rounded-lg bg-accent px-4 py-2 text-[12.5px] font-semibold text-white disabled:opacity-50"
        >
          {failed ? "Try again" : "Install"}
        </button>
      </div>
    </div>
  );
}

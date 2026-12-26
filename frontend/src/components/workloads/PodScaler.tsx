"use client";

import { useEffect, useId, useRef, useState } from "react";
import { t } from "@/lib/i18n/translate";
import { useResourceTable } from "@/lib/api/allResources";
import { scaleDeployment } from "@/lib/api/deploymentActions";
import { scaleStatefulSet } from "@/lib/api/statefulsetActions";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { ApiError } from "@/lib/api/http";
import { useCurrentCluster } from "@/lib/clusterStore";
import type { DeploymentPodRow, ScaleDownClaims } from "@/lib/types";
import { ChevronDownIcon } from "@/components/icons";
import { ConfirmModal } from "@/components/ui/ConfirmModal";

// The ring of pods with the two arrows that scale a Deployment or a StatefulSet (Roadmap Phases 154 and
// 160). It adds no write: the arrows call the same scale endpoint as the page's Scale button. Clicks are
// collected for a second, so several of them make one request; reaching 0 asks first, and so does any
// removal that would delete volume claims; an autoscaler turns the arrows off.

export const SCALE_DEBOUNCE_MS = 1000;

const HPA_KEY = "autoscaling/v2/horizontalpodautoscalers";

type Props = {
  kind: "Deployment" | "StatefulSet";
  namespace: string;
  name: string;
  desired: number;
  paused?: boolean;
  // a StatefulSet only: what removing pods does to its volume claims
  claims?: ScaleDownClaims;
  pods: DeploymentPodRow[];
  refresh: () => unknown;
  onScaled: (replicas: number) => void;
};

// Keyed by what it scales: another cluster, namespace or name is another widget, and the one left
// behind drops its waiting click, so a request can never reach an object it wasn't clicked for.
export function PodScaler(props: Props) {
  const cluster = useCurrentCluster();
  return (
    <Scaler
      key={`${cluster}/${props.kind}/${props.namespace}/${props.name}`}
      {...props}
    />
  );
}

// The autoscaler that targets this object, read as the signed-in user. A person who may not list
// HorizontalPodAutoscalers (or a failed read) gets "unknown": the arrows stay usable and say so.
function useAutoscaler(kind: Props["kind"], namespace: string, name: string) {
  const { data, error } = useResourceTable(HPA_KEY, namespace);
  if (data) {
    const ref = data.columns.findIndex((c) => c.name === "Reference");
    const hit = data.rows.find((r) => r.cells[ref] === `${kind}/${name}`);
    if (hit) return { state: "found" as const, hpa: hit.name };
    if (ref < 0 || data.truncated) return { state: "unknown" as const };
    return { state: "none" as const };
  }
  if (!error) return { state: "loading" as const };
  // a cluster that doesn't serve the kind has no autoscaler of it
  if (error instanceof ApiError && error.status === 404)
    return { state: "none" as const };
  return { state: "unknown" as const };
}

function Scaler({
  kind,
  claims,
  namespace,
  name,
  desired,
  paused,
  pods,
  refresh,
  onScaled,
}: Props) {
  const autoscaler = useAutoscaler(kind, namespace, name);
  // what was clicked and not yet seen in the cluster: from `base` replicas to `target`
  const [change, setChange] = useState<{
    base: number;
    target: number;
  } | null>(null);
  const [phase, setPhase] = useState<"idle" | "confirm" | "sending">("idle");
  const [error, setError] = useState<string | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const latest = useRef({ desired, state: autoscaler.state, claims });
  const note = useId();

  useEffect(() => {
    latest.current = { desired, state: autoscaler.state, claims };
  });
  useEffect(() => () => clearTimeout(timer.current), []);

  const blocked =
    autoscaler.state === "found" || autoscaler.state === "loading";
  const target = change?.target ?? desired;
  const busy = phase !== "idle";

  async function send(replicas: number) {
    setPhase("sending");
    try {
      const scale =
        kind === "Deployment" ? scaleDeployment : scaleStatefulSet;
      await scale(namespace, name, replicas);
      onScaled(replicas);
    } catch (err) {
      setError(friendlyErrorMessage(err));
    }
    try {
      await refresh();
    } catch {
      // the page shows its own error for a failed read
    }
    setChange(null);
    setPhase("idle");
  }

  function fire(base: number, replicas: number) {
    if (latest.current.state === "found") {
      setChange(null);
    } else if (latest.current.desired !== base) {
      setChange(null);
      setError(
        t(
          "The replica count was changed elsewhere meanwhile. Nothing was sent.",
        ),
      );
    } else if (
      replicas === 0 ||
      (latest.current.claims === "deleted" && replicas < base)
    ) {
      setPhase("confirm");
    } else {
      void send(replicas);
    }
  }

  function step(by: 1 | -1) {
    if (busy || blocked) return;
    const base = change?.base ?? desired;
    const next = Math.max(0, target + by);
    if (next === target) return;
    clearTimeout(timer.current);
    setError(null);
    if (next === base) {
      setChange(null);
      return;
    }
    setChange({ base, target: next });
    timer.current = setTimeout(() => fire(base, next), SCALE_DEBOUNCE_MS);
  }

  const counts = countPods(pods);
  const summary = t(
    "Pods: {total}. Ready: {ready}, starting: {starting}, failing: {failing}, terminating: {terminating}.",
    { total: pods.length, ...counts },
  );

  return (
    <section
      aria-label={t("Pod count")}
      className="mb-4 rounded-[10px] border border-border bg-surface p-5"
    >
      <div className="flex flex-wrap items-center gap-x-6 gap-y-4">
        <div className="flex items-center gap-3">
          <Ring counts={counts} total={pods.length} label={summary} />
          <div className="flex flex-col gap-1.5">
            <ArrowButton
              label={t("Add a pod")}
              up
              disabled={blocked}
              inactive={busy}
              describedBy={note}
              onClick={() => step(1)}
            />
            <ArrowButton
              label={t("Remove a pod")}
              disabled={blocked}
              inactive={busy || target === 0}
              describedBy={note}
              onClick={() => step(-1)}
            />
          </div>
        </div>
        <div className="min-w-0 flex-1 basis-56">
          <div role="status" className="text-[13px] font-semibold">
            {phase === "sending"
              ? t("Scaling to {n}…", { n: target })
              : change
                ? t("Will scale to {n}", { n: target })
                : t("Desired replicas: {n}", { n: desired })}
          </div>
          <ul className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-text-muted">
            {SEGMENTS.map((s) => (
              <li key={s.key} className="flex items-center gap-1.5">
                <span aria-hidden className={`h-2 w-2 rounded-full ${s.dot}`} />
                {t(s.label)}
                <span className="font-mono text-text">{counts[s.key]}</span>
              </li>
            ))}
          </ul>
          <div id={note} className="mt-2 text-[11.5px] text-text-muted">
            {autoscaler.state === "found" && (
              <div className="text-warn">
                {t(
                  "The autoscaler {hpa} (HorizontalPodAutoscaler) sets the number of pods here. Change its limits instead.",
                  { hpa: autoscaler.hpa },
                )}
              </div>
            )}
            {autoscaler.state === "unknown" && (
              <div>
                {t(
                  "Couldn't check for an autoscaler (HorizontalPodAutoscaler). If there is one, it will set the number back.",
                )}
              </div>
            )}
            {paused && (
              <div>{t("The rollout is paused. Scaling still applies.")}</div>
            )}
          </div>
          {error && (
            <div role="alert" className="mt-2 text-xs text-err wrap-anywhere">
              {error}
            </div>
          )}
        </div>
      </div>
      <ConfirmModal
        open={phase === "confirm"}
        title={t("Scale to {n}?", { n: target })}
        message={scaleDownMessage(kind, claims, name, target)}
        confirmLabel={t("Scale to {n}", { n: target })}
        danger
        onConfirm={() => void send(target)}
        onCancel={() => {
          setChange(null);
          setPhase("idle");
        }}
      />
    </section>
  );
}

// What the person is asked before pods are removed (the arrows here, and the StatefulSet page's Scale
// button). A StatefulSet's volume claims stay, unless its
// persistentVolumeClaimRetentionPolicy.whenScaled is Delete.
export function scaleDownMessage(
  kind: Props["kind"],
  claims: ScaleDownClaims | undefined,
  name: string,
  target: number,
): string {
  if (kind === "Deployment")
    return t(
      "All pods of “{name}” will be stopped. The deployment stays: scale it up to start them again.",
      { name },
    );
  if (claims === "deleted")
    return t(
      "Pods of “{name}” will be removed, {n} will remain. The volume claims (PVC) of the removed pods will be deleted (retention policy whenScaled: Delete): their data is lost unless the volume itself is retained. Scaling up creates new, empty claims.",
      { name, n: target },
    );
  if (claims === "kept")
    return t(
      "All pods of “{name}” will be stopped. The StatefulSet and its volume claims (PVC) stay, with their data: scale it up to start them again.",
      { name },
    );
  return t(
    "All pods of “{name}” will be stopped. The StatefulSet stays: scale it up to start them again.",
    { name },
  );
}

const SEGMENTS = [
  { key: "ready", label: "Ready", stroke: "stroke-ok", dot: "bg-ok" },
  { key: "starting", label: "Starting", stroke: "stroke-warn", dot: "bg-warn" },
  { key: "failing", label: "Failing", stroke: "stroke-err", dot: "bg-err" },
  {
    key: "terminating",
    label: "Terminating",
    stroke: "stroke-text-faint",
    dot: "bg-text-faint",
  },
] as const;

type Counts = Record<(typeof SEGMENTS)[number]["key"], number>;

export function countPods(pods: DeploymentPodRow[]): Counts {
  const counts = { ready: 0, starting: 0, failing: 0, terminating: 0 };
  for (const p of pods) {
    const [ready, total] = p.ready.split("/").map(Number);
    if (p.status === "Terminating") counts.terminating++;
    else if (p.statusColor === "err") counts.failing++;
    else if (p.status === "Running" && total > 0 && ready === total)
      counts.ready++;
    else counts.starting++;
  }
  return counts;
}

const RADIUS = 42;
const CIRCLE = 2 * Math.PI * RADIUS;

function Ring({
  counts,
  total,
  label,
}: {
  counts: Counts;
  total: number;
  label: string;
}) {
  // every segment is always drawn, the empty ones with no length, so that each can grow and shrink
  const arcs = SEGMENTS.map((s, i) => ({
    ...s,
    start: SEGMENTS.slice(0, i).reduce((n, x) => n + counts[x.key], 0),
  }));
  return (
    <div role="img" aria-label={label} className="relative h-28 w-28">
      <svg viewBox="0 0 100 100" className="h-full w-full -rotate-90">
        <circle
          cx="50"
          cy="50"
          r={RADIUS}
          fill="none"
          strokeWidth="10"
          className="stroke-surface-2"
        />
        {arcs.map((a) => {
          const length = total ? (counts[a.key] / total) * CIRCLE : 0;
          return (
            <circle
              key={a.key}
              data-segment={a.key}
              cx="50"
              cy="50"
              r={RADIUS}
              fill="none"
              strokeWidth="10"
              className={`${a.stroke} transition-[stroke-dasharray,stroke-dashoffset,opacity] duration-500 ease-out motion-reduce:transition-none`}
              style={{
                strokeDasharray: `${length} ${CIRCLE - length}`,
                strokeDashoffset: total ? -(a.start / total) * CIRCLE : 0,
                opacity: length ? 1 : 0,
              }}
            />
          );
        })}
      </svg>
      <div
        aria-hidden
        className="absolute inset-0 flex flex-col items-center justify-center overflow-hidden"
      >
        <span
          key={total}
          className="font-mono text-2xl font-semibold motion-safe:animate-[pod-count-in_300ms_ease-out]"
        >
          {total}
        </span>
        <span className="text-[10.5px] text-text-muted">
          {t("Pods").toLowerCase()}
        </span>
      </div>
    </div>
  );
}

// `disabled` is for what can't be used at all (an autoscaler); `inactive` only ignores clicks, so that
// the keyboard's focus stays on the button while a request is on its way.
function ArrowButton({
  label,
  up,
  disabled,
  inactive,
  describedBy,
  onClick,
}: {
  label: string;
  up?: boolean;
  disabled: boolean;
  inactive: boolean;
  describedBy: string;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      aria-describedby={describedBy}
      aria-disabled={inactive || undefined}
      disabled={disabled}
      onClick={inactive ? undefined : onClick}
      className="flex h-9 w-9 items-center justify-center rounded-lg border border-border bg-surface-2 text-text-muted transition-colors hover:border-accent hover:text-accent-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/60 disabled:cursor-not-allowed disabled:opacity-40 aria-disabled:opacity-40"
    >
      <ChevronDownIcon size={18} className={up ? "rotate-180" : undefined} />
    </button>
  );
}

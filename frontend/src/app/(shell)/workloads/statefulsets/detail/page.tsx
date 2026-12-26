"use client";

import { DetailRow } from "@/components/ui/DetailRow";
import { t } from "@/lib/i18n/translate";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";
import { useStatefulSet } from "@/lib/hooks/useWorkloads";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { StatusDot } from "@/components/ui/StatusDot";
import { WorkloadOverview } from "@/components/workloads/WorkloadOverview";
import { PodScaler } from "@/components/workloads/PodScaler";
import { scaleDownMessage } from "@/components/workloads/scaleDownMessage";
import { useClaimGuard } from "@/components/workloads/useClaimGuard";
import { DeleteWorkloadAction } from "@/components/workloads/DeleteWorkloadAction";
import { UnderlineTabs } from "@/components/ui/Tabs";
import { YamlPanel } from "@/components/editor/YamlPanel";
import { EventRow } from "@/components/ui/EventRow";
import { ActionBar, ActionButton } from "@/components/ui/ActionBar";
import { ScaleModal } from "@/components/ui/ScaleModal";
import { ConfirmModal } from "@/components/ui/ConfirmModal";
import { useCurrentCluster } from "@/lib/clusterStore";
import { Toast, type ToastState } from "@/components/ui/Toast";
import { ScaleIcon } from "@/components/icons";
import { scaleStatefulSet } from "@/lib/api/statefulsetActions";

type Tab = "overview" | "events" | "yaml";

const tabs: { key: Tab; label: string }[] = [
  { key: "overview", label: "Overview" },
  { key: "events", label: "Events" },
  { key: "yaml", label: "YAML" },
];

// A static export can't pre-render a page per statefulset name (unknowable
// at build time) — this route is a single static page,
// `/workloads/statefulsets/detail`, that reads which statefulset to show
// from `?namespace=&name=` instead of a `[namespace]/[name]` route segment.
// See AGENTS.md's "Rendering model".
export default function StatefulSetDetailPageRoute() {
  return (
    <Suspense
      fallback={<div className="p-8 text-sm text-text-muted">Loading…</div>}
    >
      <StatefulSetDetailPage />
    </Suspense>
  );
}

function StatefulSetDetailPage() {
  const searchParams = useSearchParams();
  const namespace = searchParams.get("namespace") ?? "";
  const name = searchParams.get("name") ?? "";
  const {
    data: sts,
    isLoading,
    error,
    mutate,
  } = useStatefulSet(namespace, name);
  const [tab, setTab] = useState<Tab>("overview");
  const [scaleOpen, setScaleOpen] = useState(false);
  const [scaleBusy, setScaleBusy] = useState(false);
  const { guard, claimDialog } = useClaimGuard();
  // a reduction that would delete volume claims and waits for a yes; only for the object it was asked for
  const cluster = useCurrentCluster();
  const object = `${cluster}/${namespace}/${name}`;
  const [pending, setPending] = useState<{
    object: string;
    replicas: number;
  } | null>(null);
  const asked = pending?.object === object ? pending.replicas : null;
  const [toast, setToast] = useState<ToastState>(null);

  async function handleOpenScale() {
    // Refetch *before* mounting the modal — see the Deployment detail
    // page's identical comment for why.
    await mutate();
    setScaleOpen(true);
  }

  function reportScaled(replicas: number) {
    setToast({
      type: "success",
      message:
        replicas === 1
          ? t("Scaled to 1 replica.")
          : t("Scaled to {n} replicas.", { n: replicas }),
    });
  }

  async function handleApply(replicas: number) {
    setScaleBusy(true);
    try {
      // read again: the count may have grown elsewhere, which turns an "increase" into a removal
      const fresh = (await mutate()) ?? sts;
      if (
        fresh?.scaleDownClaims === "deleted" &&
        replicas < fresh.desiredReplicas
      ) {
        setScaleOpen(false);
        setPending({ object, replicas });
        setScaleBusy(false);
        return;
      }
    } catch (err) {
      setToast({ type: "error", message: friendlyErrorMessage(err) });
      setScaleBusy(false);
      return;
    }
    await handleScale(replicas);
  }

  // confirmed: the person was already asked about the volume claims
  async function handleScale(replicas: number, confirmed = false) {
    setScaleBusy(true);
    try {
      let done = true;
      if (confirmed) await scaleStatefulSet(namespace, name, replicas, true);
      else
        done = await guard(t("Scale to {n}", { n: replicas }), (yes) =>
          yes
            ? scaleStatefulSet(namespace, name, replicas, true)
            : scaleStatefulSet(namespace, name, replicas),
        );
      if (done) reportScaled(replicas);
      setScaleOpen(false);
      setPending(null);
      await mutate();
    } catch (err) {
      setToast({ type: "error", message: friendlyErrorMessage(err) });
    } finally {
      setScaleBusy(false);
    }
  }

  if (error) {
    return (
      <div className="p-8 text-sm text-err">
        Failed to load statefulset: {friendlyErrorMessage(error)}
      </div>
    );
  }

  if (isLoading) {
    return <div className="p-8 text-sm text-text-muted">Loading…</div>;
  }

  if (!sts) {
    return (
      <div className="p-8 text-sm text-text-muted">
        StatefulSet &ldquo;{namespace}/{name}&rdquo; not found.
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-[18px] px-8 py-7">
      <div className="flex items-start justify-between">
        <div>
          <div className="font-mono text-xs text-text-faint">
            <Link href="/workloads">Workloads</Link> /{" "}
            <Link href="/workloads?tab=statefulsets">StatefulSets</Link>
          </div>
          <div className="mt-1.5 flex items-center gap-2.5">
            <span className="font-mono text-lg font-semibold">{sts.name}</span>
            <span className="flex items-center gap-1.5 rounded-full border border-border bg-surface px-2.5 py-[3px] text-xs text-text-muted">
              <StatusDot color={sts.statusColor} />
              {sts.status}
            </span>
          </div>
        </div>
        <ActionBar>
          <ActionButton
            icon={<ScaleIcon />}
            label="Scale"
            hint="Change the number of replicas"
            onClick={handleOpenScale}
          />
          <DeleteWorkloadAction
            kind="statefulsets"
            namespace={namespace}
            name={name}
          />
        </ActionBar>
      </div>

      <UnderlineTabs items={tabs} active={tab} onChange={setTab} />

      {tab === "overview" && (
        <WorkloadOverview
          resourceType="statefulsets"
          yaml={sts.yaml}
          namespace={namespace}
          name={name}
          pods={sts.pods}
          emptyLabel="No pods yet."
          podsAside={
            <PodScaler
              kind="StatefulSet"
              namespace={namespace}
              name={name}
              desired={sts.desiredReplicas}
              claims={sts.scaleDownClaims}
              pods={sts.pods}
              refresh={() => mutate()}
              onScaled={reportScaled}
            />
          }
        >
          <div className="rounded-[10px] border border-border bg-surface p-5">
            <div className="mb-3.5 text-[13px] font-semibold">Metadata</div>
            <div className="flex flex-col gap-2.5">
              <DetailRow label="Namespace" value={sts.namespace} />
              <DetailRow label="Ready" value={sts.ready} />
              <DetailRow label="Service name" value={sts.serviceName} />
              <DetailRow label="Update strategy" value={sts.updateStrategy} />
              <DetailRow label="Image" value={sts.image} />
              <DetailRow label="Age" value={sts.age} />
            </div>
            <div className="mt-4 border-t border-border pt-4">
              <div className="mb-2 text-xs text-text-muted">Labels</div>
              <div className="flex flex-wrap gap-1.5">
                {Object.entries(sts.labels).map(([k, v]) => (
                  <span
                    key={k}
                    className="rounded-md border border-border bg-surface-2 px-2 py-1 font-mono text-[11px]"
                  >
                    {k}={v}
                  </span>
                ))}
              </div>
            </div>
          </div>
        </WorkloadOverview>
      )}

      {tab === "events" && (
        <div className="flex flex-col rounded-[10px] border border-border bg-surface p-5">
          {sts.events.map((e, i) => (
            <EventRow key={i} {...e} />
          ))}
        </div>
      )}

      {tab === "yaml" && (
        <YamlPanel yaml={sts.yaml} onApplied={() => mutate()} />
      )}

      {scaleOpen && (
        <ScaleModal
          resourceName={name}
          currentReplicas={sts.desiredReplicas}
          busy={scaleBusy}
          orderNote="Scaling down a StatefulSet terminates pods one at a time, in descending ordinal order — unlike a Deployment."
          onApply={handleApply}
          onCancel={() => setScaleOpen(false)}
        />
      )}
      <ConfirmModal
        open={asked !== null}
        title={t("Scale to {n}?", { n: asked ?? 0 })}
        message={scaleDownMessage("StatefulSet", "deleted", name, asked ?? 0)}
        confirmLabel={t("Scale to {n}", { n: asked ?? 0 })}
        danger
        busy={scaleBusy}
        onConfirm={() => asked !== null && void handleScale(asked, true)}
        onCancel={() => setPending(null)}
      />
      {claimDialog}
      <Toast toast={toast} onDismiss={() => setToast(null)} />
    </div>
  );
}

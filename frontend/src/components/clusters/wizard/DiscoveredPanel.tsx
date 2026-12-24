"use client";

import { useState } from "react";
import useSWR from "swr";
import {
  addDiscoveredCluster,
  discoverClusters,
  type DiscoveredCluster,
} from "@/lib/api/clusters";
import type { ClusterType } from "@/lib/types";
import { applyErrorMessage } from "@/components/editor/useYamlApply";
import { ClusterTypeBadge } from "../ClusterTypeBadge";
import { Mode, TypeSelect, NameField, ErrorBox, AdminWarning } from "./shared";

export function DiscoveredPanel({
  onAdded,
  onClose,
  onSwitch,
}: {
  onAdded: () => void;
  onClose: () => void;
  onSwitch: (m: Mode) => void;
}) {
  const { data, isLoading, mutate, isValidating } = useSWR(
    "cluster-discover",
    discoverClusters,
    { revalidateOnFocus: false },
  );
  const [picked, setPicked] = useState<DiscoveredCluster | null>(null);
  const [name, setName] = useState("");
  const [type, setType] = useState<ClusterType | "">("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function add() {
    if (!picked) return;
    setBusy(true);
    setError(null);
    try {
      await addDiscoveredCluster({
        id: picked.id,
        name: name.trim() || undefined,
        type: type || undefined,
      });
      onAdded();
      onClose();
    } catch (err) {
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  if (isLoading || !data) {
    return <div className="p-6 text-sm text-text-muted">Scanning…</div>;
  }
  if (!data.available) {
    return (
      <div className="flex flex-col gap-3">
        <div className="rounded-lg border border-border bg-surface-2 p-4 text-sm text-text-muted">
          {data.reason}
        </div>
        <div className="rounded-lg border border-border bg-surface-2 p-4 text-xs text-text-muted">
          <div className="font-semibold text-text">
            To add a cluster that runs on your own machine anyway
          </div>
          <div className="mt-1.5">
            Print its kubeconfig in a terminal on that machine and paste it into{" "}
            <button
              type="button"
              onClick={() => onSwitch("kubeconfig")}
              className="text-accent-text"
            >
              Import via kubeconfig
            </button>
            :
          </div>
          <pre className="mt-1.5 overflow-auto rounded-md bg-code-bg p-2.5 font-mono text-[11px]">
            kubectl config get-contexts{"\n"}kubectl config view --raw --minify
            --flatten --context &lt;context-name&gt;
          </pre>
          <div className="mt-1.5">
            The cluster&apos;s address must be reachable from where Vinaire runs
            (inside a cluster, <span className="font-mono">127.0.0.1</span>{" "}
            means the pod itself — use the machine&apos;s LAN address or{" "}
            <span className="font-mono">host.docker.internal</span> for k3d on
            Docker Desktop).
          </div>
        </div>
      </div>
    );
  }

  if (picked) {
    return (
      <div className="flex flex-col gap-4">
        <div className="rounded-lg border border-border bg-surface-2 p-3 text-xs">
          <div className="font-mono text-[12.5px]">{picked.context}</div>
          <div className="mt-1 text-text-muted">
            {picked.server} · from {picked.source}
          </div>
        </div>
        <NameField value={name} onChange={setName} />
        <TypeSelect value={type} onChange={setType} />
        <div className="text-xs text-text-faint">
          Only this one cluster&apos;s credentials are taken from the file —
          nothing else in it is read or kept.
        </div>
        {picked.clusterAdmin && <AdminWarning />}
        <ErrorBox message={error} />
        <div className="flex justify-end gap-2.5">
          <button
            type="button"
            onClick={() => setPicked(null)}
            disabled={busy}
            className="rounded-lg border border-border bg-surface-2 px-3.5 py-2 text-[12.5px]"
          >
            Back
          </button>
          <button
            type="button"
            onClick={() => void add()}
            disabled={busy}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
          >
            {busy ? "Connecting…" : "Add cluster"}
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center justify-between">
        <div className="text-xs text-text-faint">
          Looked in: {data.searchedPaths.join(", ")}
        </div>
        <button
          type="button"
          onClick={() => void mutate()}
          disabled={isValidating}
          className="rounded-lg border border-border bg-surface-2 px-3 py-1.5 text-xs"
        >
          {isValidating ? "Scanning…" : "Rescan"}
        </button>
      </div>

      {data.candidates.length === 0 && (
        <div className="rounded-lg border border-border bg-surface-2 p-4 text-sm text-text-muted">
          No kubeconfig with any cluster in it was found at those locations.
        </div>
      )}

      {data.candidates.map((c) => (
        <div
          key={c.id}
          className={`flex items-center justify-between gap-3 rounded-lg border border-border bg-surface-2 p-3 ${
            c.alreadyAdded ? "border-dashed" : ""
          }`}
        >
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <span className="font-mono text-[12.5px]">{c.context}</span>
              <ClusterTypeBadge type={c.type} />
              <span
                className={`text-[11px] ${c.reachable ? "text-ok" : "text-text-faint"}`}
              >
                {c.reachable ? "reachable" : "not reachable"}
              </span>
            </div>
            <div className="mt-0.5 truncate text-[11px] text-text-muted">
              {c.server}
              {c.version ? ` · ${c.version}` : ""}
              {c.clusterAdmin ? " · cluster-admin" : ""}
            </div>
            {c.problem && (
              <div className="mt-1 text-[11px] text-err">{c.problem}</div>
            )}
          </div>
          {c.alreadyAdded ? (
            <span className="text-xs text-text-faint">already added</span>
          ) : (
            <button
              type="button"
              disabled={!!c.problem || !c.reachable}
              onClick={() => {
                setPicked(c);
                setName(c.name);
                setType("");
              }}
              className="rounded-lg bg-accent px-3 py-1.5 text-xs font-semibold text-white disabled:opacity-50"
            >
              Add
            </button>
          )}
        </div>
      ))}

      {data.unreadable.map((u) => (
        <div
          key={u.path}
          className="rounded-lg border border-warn/30 bg-surface-2 p-3 text-xs text-warn"
        >
          <div className="font-mono">{u.path}</div>
          <div className="mt-1 text-text-muted">{u.hint}</div>
        </div>
      ))}
      {data.listeningApis.map((l) => (
        <div
          key={l.address}
          className="rounded-lg border border-border bg-surface-2 p-3 text-xs text-text-muted"
        >
          <span className="font-mono">{l.address}</span> — {l.note}
        </div>
      ))}
    </div>
  );
}

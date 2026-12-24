"use client";

import type { ClusterType } from "@/lib/types";
import { inputClass } from "@/components/ssh/shared";
import { clusterTypeLabels, clusterTypes } from "../ClusterTypeBadge";

export type Mode =
  "discovered" | "kubeconfig" | "ssh-import" | "ssh-create" | "token";

export const modeInfo: Record<Mode, { title: string; blurb: string }> = {
  discovered: {
    title: "Found on this machine",
    blurb:
      "Another cluster running next to Vinaire — a second k3s, k3d, kind or minikube — found from the kubeconfig files Vinaire can read.",
  },
  "ssh-import": {
    title: "Import existing (SSH)",
    blurb:
      "A k3s server on another machine: Vinaire logs in over SSH, reads its kubeconfig and connects.",
  },
  "ssh-create": {
    title: "Create new (SSH)",
    blurb:
      "A clean server becomes a new single-server k3s cluster, installed by Vinaire over SSH.",
  },
  token: {
    title: "Server URL + token",
    blurb:
      "The cluster's API address and a ServiceAccount token — the narrowest credential, and the safest to hand over.",
  },
  kubeconfig: {
    title: "Import via kubeconfig",
    blurb:
      "Paste or upload a kubeconfig — any distribution, including managed clusters. No SSH involved.",
  },
};

export const TypeSelect = ({
  value,
  onChange,
}: {
  value: ClusterType | "";
  onChange: (v: ClusterType | "") => void;
}) => (
  <label className="flex flex-col gap-1.5 text-xs text-text-muted">
    Cluster type
    <select
      aria-label="Cluster type"
      value={value}
      onChange={(e) => onChange(e.target.value as ClusterType | "")}
      className={inputClass}
    >
      <option value="">Detect automatically</option>
      {clusterTypes.map((t) => (
        <option key={t} value={t}>
          {clusterTypeLabels[t]}
        </option>
      ))}
    </select>
  </label>
);

export const NameField = ({
  value,
  onChange,
}: {
  value: string;
  onChange: (v: string) => void;
}) => (
  <label className="flex flex-col gap-1.5 text-xs text-text-muted">
    Name in Vinaire
    <input
      aria-label="Cluster name"
      value={value}
      onChange={(e) => onChange(e.target.value)}
      placeholder="home-lab"
      className={inputClass}
    />
  </label>
);

export function ErrorBox({ message }: { message: string | null }) {
  if (!message) return null;
  return (
    <div className="rounded-lg border border-err/30 bg-surface-2 p-3 text-xs text-err">
      {message}
    </div>
  );
}

export const AdminWarning = () => (
  <div className="rounded-lg border border-warn/30 bg-surface-2 p-3 text-xs text-warn">
    This credential can do <b>everything</b> in that cluster. Vinaire keeps it
    encrypted, but whoever controls Vinaire then controls that cluster too.
    Where you can, create a ServiceAccount with only the permissions you need
    and use its token instead.
  </div>
);

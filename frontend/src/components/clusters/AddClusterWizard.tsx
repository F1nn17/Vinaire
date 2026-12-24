"use client";

import { useState } from "react";
import useSWR from "swr";
import { getClusterManagement } from "@/lib/api/clusters";
import { Mode, modeInfo } from "./wizard/shared";
import { DiscoveredPanel } from "./wizard/DiscoveredPanel";
import { TokenPanel } from "./wizard/TokenPanel";
import { KubeconfigPanel } from "./wizard/KubeconfigPanel";
import { SshPanel } from "./wizard/SshPanel";
import { Dialog } from "@/components/ui/Dialog";

// "Add cluster" (Roadmap Phase 34): four ways to connect a cluster, one
// wizard. Nothing is stored until Vinaire has actually connected to the
// cluster; secrets typed here stay in this component's state and are wiped once
// sent.
export function AddClusterWizard({
  onClose,
  onAdded,
  onAddNodes,
}: {
  onClose: () => void;
  onAdded: () => void;
  // Called after a *created* cluster, for the optional "add worker nodes" step.
  onAddNodes: (clusterName: string) => void;
}) {
  const [mode, setMode] = useState<Mode | null>(null);
  const { data: mgmt } = useSWR("cluster-management", getClusterManagement);

  return (
    <Dialog
      onClose={onClose}
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4"
    >
      <div className="flex max-h-[92vh] w-full max-w-2xl flex-col rounded-xl border border-border bg-surface p-5">
        <div className="flex items-center justify-between">
          <div data-dialog-title className="text-sm font-semibold">
            Add cluster
            {mode && (
              <span className="font-normal text-text-muted">
                {" "}
                — {modeInfo[mode].title}
              </span>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close"
            className="text-text-muted"
          >
            ✕
          </button>
        </div>

        <div className="mt-4 overflow-auto pr-1">
          {!mgmt ? (
            <div className="p-6 text-sm text-text-muted">Loading…</div>
          ) : !mgmt.available ? (
            <div className="rounded-lg border border-border bg-surface-2 p-4 text-sm text-text-muted">
              {mgmt.reason}
            </div>
          ) : mode === null ? (
            <div className="flex flex-col gap-3">
              <div className="text-xs text-text-faint">
                Added clusters are kept encrypted
                {mgmt.store === "file"
                  ? " in Vinaire's data directory"
                  : " in a Secret in Vinaire's namespace"}
                {mgmt.encrypted
                  ? "."
                  : " — but this install has no encryption key yet, so they are stored UNENCRYPTED. Set CLUSTER_STORE_KEY or grant access to the vinaire-clusters-key Secret."}
              </div>
              {(Object.keys(modeInfo) as Mode[]).map((m) => (
                <button
                  key={m}
                  type="button"
                  onClick={() => setMode(m)}
                  className="rounded-lg border border-border bg-surface-2 p-3.5 text-left hover:border-accent"
                >
                  <div className="text-[13px] font-semibold">
                    {modeInfo[m].title}
                  </div>
                  <div className="mt-1 text-xs text-text-muted">
                    {modeInfo[m].blurb}
                  </div>
                </button>
              ))}
            </div>
          ) : mode === "discovered" ? (
            <DiscoveredPanel
              onAdded={onAdded}
              onClose={onClose}
              onSwitch={setMode}
            />
          ) : mode === "kubeconfig" ? (
            <KubeconfigPanel onAdded={onAdded} onClose={onClose} />
          ) : mode === "token" ? (
            <TokenPanel onAdded={onAdded} onClose={onClose} />
          ) : (
            <SshPanel
              mode={mode === "ssh-create" ? "create" : "import"}
              onAdded={onAdded}
              onClose={onClose}
              onAddNodes={onAddNodes}
            />
          )}
        </div>

        {mode !== null && mgmt?.available && (
          <div className="mt-3">
            <button
              type="button"
              onClick={() => setMode(null)}
              className="text-xs text-text-muted"
            >
              ← Choose another way
            </button>
          </div>
        )}
      </div>
    </Dialog>
  );
}

// --- Found on this machine ---

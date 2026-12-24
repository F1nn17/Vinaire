"use client";

import { useEffect, useRef, useState } from "react";
import { fetchClusterHostKey, startClusterSsh } from "@/lib/api/clusters";
import {
  useProvisionOptions,
  type HostKey,
  type ProvisionEvent,
  type Provider,
} from "@/lib/api/provision";
import { ResetServerModal } from "@/components/ssh/ResetServerModal";
import { watchProvisionJob } from "@/lib/provisionWatch";
import { applyErrorMessage } from "@/components/editor/useYamlApply";
import {
  Fingerprint,
  LogPane,
  TargetFields,
  emptyTarget,
  inputClass,
  targetComplete,
  toSshTarget,
  type TargetForm,
} from "@/components/ssh/shared";
import { NameField, ErrorBox } from "./shared";

export type SshPhase = "form" | "confirm" | "running" | "done";

export function SshPanel({
  mode,
  onAdded,
  onClose,
  onAddNodes,
}: {
  mode: "import" | "create";
  onAdded: () => void;
  onClose: () => void;
  onAddNodes: (clusterName: string) => void;
}) {
  const [phase, setPhase] = useState<SshPhase>("form");
  const [name, setName] = useState("");
  const [node, setNode] = useState<TargetForm>(emptyTarget("root"));
  const [address, setAddress] = useState("");
  const [serverUrl, setServerUrl] = useState("");
  const [version, setVersion] = useState("");
  // Roadmap Phase 35: which distribution to install/import, and kubeadm's options.
  const [provider, setProvider] = useState<Provider>("k3s");
  const { data: options } = useProvisionOptions();
  const [minor, setMinor] = useState("");
  const [cni, setCni] = useState("");
  const [singleNode, setSingleNode] = useState(false);
  const [cpEndpoint, setCpEndpoint] = useState("");
  const [resetOpen, setResetOpen] = useState(false);
  const [hostKey, setHostKey] = useState<HostKey | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [events, setEvents] = useState<ProvisionEvent[]>([]);
  const [result, setResult] = useState<{
    ok: boolean;
    text: string;
  } | null>(null);
  const logRef = useRef<HTMLDivElement>(null);
  const stopRef = useRef<(() => void) | null>(null);

  useEffect(() => () => stopRef.current?.(), []);
  useEffect(() => {
    const el = logRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [events]);

  const valid = name.trim() !== "" && targetComplete(node);

  async function cont() {
    setBusy(true);
    setError(null);
    try {
      setHostKey(
        await fetchClusterHostKey(node.host.trim(), Number(node.port)),
      );
      setConfirmed(false);
      setPhase("confirm");
    } catch (err) {
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function start() {
    if (!hostKey) return;
    setBusy(true);
    setError(null);
    try {
      const { jobId } = await startClusterSsh(mode, {
        provider,
        name: name.trim(),
        node: toSshTarget(node, hostKey.fingerprint),
        address: address.trim() || undefined,
        serverUrl: serverUrl.trim() || undefined,
        version: provider === "k3s" ? version.trim() || undefined : undefined,
        kubeadm:
          provider === "kubeadm" && mode === "create"
            ? {
                minor: minor || undefined,
                cni: cni || undefined,
                singleNode,
                controlPlaneEndpoint: cpEndpoint.trim() || undefined,
              }
            : undefined,
      });
      // Request sent: don't keep the secrets around in the page.
      setNode((n) => ({ ...n, password: "", privateKey: "", passphrase: "" }));
      setPhase("running");
      stopRef.current = watchProvisionJob(jobId, (evs) => {
        setEvents((prev) => {
          const seen = new Set(prev.map((e) => e.seq));
          const fresh = evs.filter((e) => !seen.has(e.seq));
          return fresh.length === 0 ? prev : [...prev, ...fresh];
        });
        const last = evs.find((e) => e.kind === "status");
        if (last?.status && last.status !== "running") {
          const ok = last.status === "succeeded";
          setResult({
            ok,
            text: ok ? `Cluster "${name.trim()}" is added.` : last.text,
          });
          setPhase("done");
          if (ok) onAdded();
        }
      });
    } catch (err) {
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-4">
      {phase === "form" && (
        <>
          <NameField value={name} onChange={setName} />
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            Distribution
            <select
              aria-label="Distribution"
              value={provider}
              onChange={(e) => setProvider(e.target.value as Provider)}
              className={inputClass}
            >
              <option value="k3s">k3s (lightweight Kubernetes)</option>
              <option value="kubeadm">
                Kubernetes (kubeadm, Debian/Ubuntu)
              </option>
            </select>
          </label>
          <TargetFields
            title={
              mode === "create"
                ? "Clean server"
                : provider === "kubeadm"
                  ? "Server with a kubeadm control plane"
                  : "Server with k3s"
            }
            value={node}
            onChange={setNode}
            idPrefix="cluster"
          />
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            {mode === "create"
              ? "Address the cluster will be reached by (its certificate will cover it)"
              : "Address to connect to the cluster by (optional)"}
            <input
              aria-label="Cluster address"
              value={address}
              onChange={(e) => setAddress(e.target.value)}
              placeholder={node.host || "defaults to the SSH host"}
              className={inputClass}
            />
            <span className="text-[11px] text-text-faint">
              {provider === "kubeadm"
                ? "The API certificate is issued for this address (--apiserver-cert-extra-sans), so connecting by another address fails TLS verification."
                : "k3s issues its certificate without the machine's public address unless told to, so connecting by another address fails TLS verification."}
            </span>
          </label>
          <label className="flex flex-col gap-1.5 text-xs text-text-muted">
            Full API URL (optional — overrides the above, e.g. a forwarded port)
            <input
              aria-label="API URL"
              value={serverUrl}
              onChange={(e) => setServerUrl(e.target.value)}
              placeholder="https://10.0.0.20:6443"
              className={inputClass}
            />
          </label>
          {mode === "create" && provider === "kubeadm" && (
            <div className="flex flex-col gap-3 rounded-lg border border-border bg-surface-2 p-3">
              <div className="text-xs font-semibold">Kubernetes (kubeadm)</div>
              <div className="grid grid-cols-2 gap-3">
                <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                  Kubernetes version
                  <select
                    aria-label="Kubernetes version"
                    value={minor}
                    onChange={(e) => setMinor(e.target.value)}
                    className={inputClass}
                  >
                    <option value="">
                      Default
                      {options
                        ? ` (${options.kubeadm.versions.find((v) => v.default)?.minor})`
                        : ""}
                    </option>
                    {options?.kubeadm.versions.map((v) => (
                      <option key={v.minor} value={v.minor}>
                        {v.minor}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                  Pod network (CNI)
                  <select
                    aria-label="Pod network"
                    value={cni}
                    onChange={(e) => setCni(e.target.value)}
                    className={inputClass}
                  >
                    {options?.kubeadm.cnis.map((c) => (
                      <option key={c.name} value={c.name}>
                        {c.label} {c.version}
                        {c.default ? " (default)" : ""}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
              <label className="flex items-center gap-2 text-xs text-text-muted">
                <input
                  type="checkbox"
                  checked={singleNode}
                  onChange={(e) => setSingleNode(e.target.checked)}
                />
                Single node — let workloads run on the control plane too
              </label>
              <label className="flex flex-col gap-1.5 text-xs text-text-muted">
                Control-plane endpoint (optional)
                <input
                  aria-label="Control-plane endpoint"
                  value={cpEndpoint}
                  onChange={(e) => setCpEndpoint(e.target.value)}
                  placeholder="k8s.example.com:6443"
                  className={inputClass}
                />
                <span className="text-[11px] text-warn">
                  A VIP or DNS name for the API. Set this now if you might ever
                  want high availability — adding it after the cluster exists is
                  very hard.
                </span>
              </label>
              <div className="text-[11px] text-text-faint">
                Needs a Debian or Ubuntu server with at least 2 CPUs and 2 GB
                RAM that can reach pkgs.k8s.io and registry.k8s.io. Versions and
                pod networks are pinned in this Vinaire&apos;s configuration.
              </div>
            </div>
          )}
          {mode === "create" && provider === "k3s" && (
            <label className="flex flex-col gap-1.5 text-xs text-text-muted">
              k3s version (optional)
              <input
                aria-label="k3s version"
                value={version}
                onChange={(e) => setVersion(e.target.value)}
                placeholder="latest stable"
                className={inputClass}
              />
            </label>
          )}
        </>
      )}

      {phase === "confirm" && hostKey && (
        <div className="flex flex-col gap-4">
          <div className="text-xs text-text-muted">
            Before any credentials are sent, confirm this is the server you
            meant: run{" "}
            <span className="font-mono">
              ssh-keygen -lf /etc/ssh/ssh_host_*_key.pub
            </span>{" "}
            on it and compare. If they differ, stop — someone may be
            intercepting the connection.
          </div>
          <Fingerprint
            label={mode === "create" ? "Clean server" : "Server"}
            hostKey={hostKey}
            host={node.host}
            confirmed={confirmed}
            onConfirm={setConfirmed}
          />
        </div>
      )}

      {(phase === "running" || phase === "done") && (
        <>
          <LogPane
            events={events}
            running={phase === "running"}
            paneRef={logRef}
          />
          {result && (
            <div
              className={`rounded-lg border bg-surface-2 p-3 text-xs ${
                result.ok ? "border-ok/30 text-ok" : "border-err/30 text-err"
              }`}
            >
              {result.text}
            </div>
          )}
          {result?.ok && mode === "create" && provider === "kubeadm" && (
            <div className="rounded-lg border border-border bg-surface-2 p-3 text-xs text-text-muted">
              <div className="font-semibold text-text">
                A kubeadm cluster starts empty — what to install next
              </div>
              <ul className="mt-1.5 list-disc pl-5">
                <li>
                  An <b>Ingress controller</b> to expose services outside the
                  cluster.
                </li>
                <li>
                  A <b>StorageClass</b> (e.g. local-path or your CSI driver), or
                  PersistentVolumeClaims stay Pending.
                </li>
                <li>
                  <b>metrics-server</b> — without it CPU/memory show as
                  &ldquo;unavailable&rdquo; in Vinaire.
                </li>
              </ul>
              <div className="mt-1.5 text-text-faint">
                Vinaire&apos;s Marketplace will install these in one click (a
                later phase); until then use Helm or kubectl.
              </div>
            </div>
          )}
        </>
      )}

      {resetOpen && (
        <ResetServerModal
          provider={provider}
          host={node.host}
          port={node.port}
          username={node.username}
          onClose={() => setResetOpen(false)}
        />
      )}

      <ErrorBox message={error} />

      <div className="flex justify-end gap-2.5">
        {phase === "confirm" && (
          <button
            type="button"
            onClick={() => setPhase("form")}
            disabled={busy}
            className="rounded-lg border border-border bg-surface-2 px-3.5 py-2 text-[12.5px]"
          >
            Back
          </button>
        )}
        {phase === "form" && (
          <button
            type="button"
            onClick={() => void cont()}
            disabled={!valid || busy}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
          >
            {busy ? "Checking host…" : "Continue"}
          </button>
        )}
        {phase === "confirm" && (
          <button
            type="button"
            onClick={() => void start()}
            disabled={!confirmed || busy}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
          >
            {busy
              ? "Starting…"
              : mode === "create"
                ? "Create cluster"
                : "Import cluster"}
          </button>
        )}
        {phase === "done" && result && !result.ok && (
          <button
            type="button"
            onClick={() => setResetOpen(true)}
            className="rounded-lg border border-err/40 bg-surface-2 px-3.5 py-2 text-[12.5px] text-err"
          >
            Reset this server…
          </button>
        )}
        {phase === "done" && result?.ok && mode === "create" && (
          <button
            type="button"
            onClick={() => onAddNodes(name.trim())}
            className="rounded-lg border border-border bg-surface-2 px-3.5 py-2 text-[12.5px]"
          >
            Add worker nodes…
          </button>
        )}
        {phase === "done" && (
          <button
            type="button"
            onClick={onClose}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white"
          >
            Close
          </button>
        )}
      </div>
    </div>
  );
}

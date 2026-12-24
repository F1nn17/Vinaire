import { apiFetch } from "./http";
import type { HostKey } from "./provision";

// The SSH terminal on a node (owner's decision of 2026-12-23). Off unless the operator switches it on.
export type NodeTerminalStatus = {
  enabled: boolean;
  nodes: { node: string; address: string; controlPlane: boolean }[];
};

export function getNodeTerminal(): Promise<NodeTerminalStatus> {
  return apiFetch<NodeTerminalStatus>("/api/v1/nodes/terminal");
}

export function fetchNodeHostKey(host: string, port: number): Promise<HostKey> {
  return apiFetch<HostKey>("/api/v1/nodes/terminal/hostkey", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ host, port }),
  });
}

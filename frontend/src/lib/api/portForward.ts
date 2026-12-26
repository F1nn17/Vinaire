import { apiFetch } from "./http";

// Roadmap Phase 170: whether forwarded apps have hosts of their own
// (PORTFORWARD_DOMAIN), and if so, the address and single-use code of one.
export function getPortForwardHosts(): Promise<{ separateHosts: boolean }> {
  return apiFetch("/api/v1/port-forwards");
}

export function openPortForward(target: {
  namespace: string;
  pod: string;
  port: number;
  https: boolean;
}): Promise<{ url: string; code: string }> {
  return apiFetch("/api/v1/port-forwards", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(target),
  });
}

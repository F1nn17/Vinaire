import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import PodDetailPage from "@/app/(shell)/workloads/pods/detail/page";
import { ApiError } from "@/lib/api/http";
import { button, click } from "./helpers";

// Roadmap Phase 173: when the right to a pod is taken away, the page says it was refused, and what is already on
// screen (a terminal with the reason it closed) stays.

const pod = {
  name: "web",
  namespace: "app",
  status: "Running",
  statusColor: "ok",
  hasController: true,
  diagnosis: [],
  labels: {},
  cpu: {},
  memory: {},
  containers: [],
  events: [],
  ports: [],
};
let state: { data?: typeof pod; error?: Error };

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("namespace=app&name=web"),
  useRouter: () => ({ push: vi.fn() }),
}));
vi.mock("@/components/metrics/MetricsPanel", () => ({
  MetricsPanel: () => null,
}));
vi.mock("@/components/workloads/ConfigRefs", () => ({
  ConfigRefs: () => null,
}));
vi.mock("@/app/(shell)/workloads/pods/detail/TerminalTab", () => ({
  TerminalTab: () => <div>session closed: rights-revoked</div>,
}));
vi.mock("@/lib/hooks/useWorkloads", () => ({
  usePod: () => ({ ...state, isLoading: false, mutate: vi.fn() }),
}));

const refused = new ApiError(403, 'User "ann" cannot get resource "pods"');

describe("a pod that may no longer be read", () => {
  beforeEach(() => {
    state = { data: pod };
  });

  it("keeps the terminal on screen and says the refusal", async () => {
    const { rerender } = render(<PodDetailPage />);
    await click(button("Terminal"));
    state = { data: pod, error: refused };
    rerender(<PodDetailPage />);
    expect(screen.getByText("session closed: rights-revoked")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain(
      "You don't have permission for this",
    );
    expect(screen.queryByText(/not found/)).toBeNull();
  });

  it("says the refusal when there is nothing to show yet", () => {
    state = { error: refused };
    render(<PodDetailPage />);
    expect(screen.getByText(/You don't have permission for this/)).toBeTruthy();
    expect(screen.queryByText(/not found/)).toBeNull();
  });
});

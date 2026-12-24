import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import DeploymentDetailPage from "@/app/(shell)/workloads/deployments/detail/page";
import {
  deleteDeployment,
  restartDeployment,
} from "@/lib/api/deploymentActions";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("namespace=app&name=web"),
  useRouter: () => ({ push: vi.fn() }),
}));
vi.mock("@/components/workloads/WorkloadOverview", () => ({
  WorkloadOverview: () => null,
}));
vi.mock("@/components/editor/YamlPanel", () => ({ YamlPanel: () => null }));
vi.mock("@/lib/hooks/useWorkloads", () => ({
  useDeployment: () => ({
    data: {
      name: "web",
      namespace: "app",
      paused: false,
      readySummary: "1/1",
      statusColor: "ok",
      desiredReplicas: 1,
      revisions: [],
    },
    isLoading: false,
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/api/deploymentActions", () => ({
  deleteDeployment: vi.fn(async () => {}),
  restartDeployment: vi.fn(async () => {}),
}));

describe("a deployment's page", () => {
  it.each([
    ["Restart rollout", restartDeployment],
    ["Delete", deleteDeployment],
  ] as const)("%s asks first", async (label, call) => {
    render(<DeploymentDetailPage />);
    fireEvent.click(screen.getByRole("button", { name: label }));
    expect(call).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(call).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: label }));
    const buttons = screen
      .getAllByRole("button")
      .filter((b) => b.closest(".fixed"));
    fireEvent.click(buttons.at(-1)!);
    await waitFor(() =>
      expect(call).toHaveBeenCalledExactlyOnceWith("app", "web"),
    );
  });
});

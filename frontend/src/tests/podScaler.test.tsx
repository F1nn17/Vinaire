import { act, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { PodScaler } from "@/components/workloads/PodScaler";
import { useResourceTable } from "@/lib/api/allResources";
import { scaleDeployment } from "@/lib/api/deploymentActions";
import { ApiError } from "@/lib/api/http";
import { scaleStatefulSet } from "@/lib/api/statefulsetActions";
import type { DeploymentPodRow, ScaleDownClaims } from "@/lib/types";
import { button, click } from "./helpers";

vi.mock("@/lib/api/allResources", () => ({ useResourceTable: vi.fn() }));
vi.mock("@/lib/api/deploymentActions", () => ({ scaleDeployment: vi.fn() }));
vi.mock("@/lib/api/statefulsetActions", () => ({ scaleStatefulSet: vi.fn() }));

const pod = (name: string, over: Partial<DeploymentPodRow> = {}) => ({
  name,
  node: "n1",
  ready: "1/1",
  status: "Running",
  statusColor: "ok" as const,
  age: "1d",
  ...over,
});

// what the list of autoscalers answers
const hpas = (reference?: string, error?: unknown) =>
  vi.mocked(useResourceTable).mockReturnValue({
    data: error
      ? undefined
      : {
          columns: [{ name: "Name" }, { name: "Reference" }],
          rows: reference
            ? [{ name: "web-hpa", cells: ["web-hpa", reference] }]
            : [],
          namespaced: true,
        },
    error,
  } as unknown as ReturnType<typeof useResourceTable>);

const scale = vi.mocked(scaleDeployment);
const onScaled = vi.fn();

function scaler(over: { name?: string; desired?: number } = {}) {
  return (
    <PodScaler
      kind="Deployment"
      namespace="app"
      name={over.name ?? "web"}
      desired={over.desired ?? 2}
      paused={false}
      pods={[pod("a"), pod("b")]}
      refresh={vi.fn()}
      onScaled={onScaled}
    />
  );
}

const wait = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
const add = () => click(button("Add a pod"));
const remove = () => click(button("Remove a pod"));
const status = () => screen.getByRole("status").textContent;

beforeEach(() => {
  vi.useFakeTimers();
  scale.mockReset().mockResolvedValue(undefined);
  onScaled.mockReset();
  hpas();
});

describe("the arrows next to a deployment's ring of pods", () => {
  it("make one request for several clicks, after a second", async () => {
    render(scaler());
    await add();
    await wait(600);
    await add();
    await add();
    expect(status()).toBe("Will scale to 5");
    await wait(999);
    expect(scale).not.toHaveBeenCalled();
    await wait(1);
    expect(scale).toHaveBeenCalledExactlyOnceWith("app", "web", 5);
    expect(onScaled).toHaveBeenCalledExactlyOnceWith(5);
  });

  it("make none when the clicks cancel out", async () => {
    render(scaler());
    await add();
    await remove();
    await wait(5000);
    expect(scale).not.toHaveBeenCalled();
  });

  it("ask before 0, and Cancel sends nothing", async () => {
    render(scaler());
    await remove();
    await remove();
    await wait(1000);
    expect(screen.getByText("Scale to 0?")).toBeTruthy();
    await click(button("Cancel"));
    await wait(5000);
    expect(scale).not.toHaveBeenCalled();
    expect(status()).toBe("Desired replicas: 2");

    await remove();
    await remove();
    await wait(1000);
    await click(button("Scale to 0"));
    expect(scale).toHaveBeenCalledExactlyOnceWith("app", "web", 0);
  });

  it("are off when an autoscaler targets the deployment", async () => {
    hpas("Deployment/web");
    render(scaler());
    expect(button("Add a pod").disabled).toBe(true);
    expect(button("Remove a pod").disabled).toBe(true);
    expect(screen.getByText(/web-hpa/)).toBeTruthy();
    await add();
    await wait(2000);
    expect(scale).not.toHaveBeenCalled();
  });

  it("are on when the autoscaler is another object's", () => {
    hpas("StatefulSet/web");
    render(scaler());
    expect(button("Add a pod").disabled).toBe(false);
  });

  it("stay usable and say so when autoscalers can't be listed", () => {
    hpas(undefined, new ApiError(403, "forbidden"));
    render(scaler());
    expect(button("Add a pod").disabled).toBe(false);
    expect(screen.getByText(/Couldn't check for an autoscaler/)).toBeTruthy();
  });

  it("show the error and take the target back", async () => {
    scale.mockRejectedValue(new ApiError(403, "no rights to scale"));
    render(scaler());
    await add();
    await wait(1000);
    expect(screen.getByRole("alert").textContent).toContain(
      "no rights to scale",
    );
    expect(status()).toBe("Desired replicas: 2");
    expect(onScaled).not.toHaveBeenCalled();
  });

  it("send nothing after another deployment is opened or the page is left", async () => {
    const view = render(scaler());
    await add();
    view.rerender(scaler({ name: "other" }));
    await wait(5000);
    expect(scale).not.toHaveBeenCalled();
    expect(status()).toBe("Desired replicas: 2");

    await add();
    view.unmount();
    await wait(5000);
    expect(scale).not.toHaveBeenCalled();
  });

  it("send nothing when the count was changed elsewhere meanwhile", async () => {
    const view = render(scaler());
    await add();
    view.rerender(scaler({ desired: 7 }));
    await wait(1000);
    expect(scale).not.toHaveBeenCalled();
    expect(screen.getByRole("alert").textContent).toContain("elsewhere");
  });
});

const scaleSts = vi.mocked(scaleStatefulSet);

function stsScaler(
  over: { name?: string; desired?: number; claims?: ScaleDownClaims } = {},
) {
  return (
    <PodScaler
      kind="StatefulSet"
      namespace="app"
      name={over.name ?? "db"}
      desired={over.desired ?? 2}
      claims={over.claims ?? "kept"}
      pods={[pod("db-0"), pod("db-1")]}
      refresh={vi.fn()}
      onScaled={onScaled}
    />
  );
}

describe("the arrows next to a StatefulSet's ring of pods", () => {
  beforeEach(() => {
    scaleSts.mockReset().mockResolvedValue(undefined);
  });

  it("make one StatefulSet request for several clicks", async () => {
    render(stsScaler());
    await add();
    await add();
    await wait(1000);
    expect(scaleSts).toHaveBeenCalledExactlyOnceWith("app", "db", 4);
    expect(scale).not.toHaveBeenCalled();
    expect(onScaled).toHaveBeenCalledExactlyOnceWith(4);
  });

  it("remove a pod without a question while some remain and claims stay", async () => {
    render(stsScaler());
    await remove();
    await wait(1000);
    expect(scaleSts).toHaveBeenCalledExactlyOnceWith("app", "db", 1);
  });

  it.each([
    ["kept", /volume claims \(PVC\) stay/],
    ["none", /The StatefulSet stays/],
    ["deleted", /will be deleted/],
  ] as const)("ask before 0, claims %s", async (claims, text) => {
    render(stsScaler({ claims }));
    await remove();
    await remove();
    await wait(1000);
    expect(screen.getByText(text)).toBeTruthy();
    await click(button("Cancel"));
    await wait(5000);
    expect(scaleSts).not.toHaveBeenCalled();
  });

  it("ask before any removal that deletes volume claims", async () => {
    render(stsScaler({ claims: "deleted" }));
    await remove();
    await wait(1000);
    expect(scaleSts).not.toHaveBeenCalled();
    expect(screen.getByText(/will be deleted/)).toBeTruthy();
    await click(button("Scale to 1"));
    expect(scaleSts).toHaveBeenCalledExactlyOnceWith("app", "db", 1, true);
  });

  it("are off when an autoscaler targets the StatefulSet", () => {
    hpas("StatefulSet/db");
    render(stsScaler());
    expect(button("Add a pod").disabled).toBe(true);
    expect(button("Remove a pod").disabled).toBe(true);
  });

  it("show the error and take the target back", async () => {
    scaleSts.mockRejectedValue(new ApiError(403, "no rights to scale"));
    render(stsScaler());
    await add();
    await wait(1000);
    expect(screen.getByRole("alert").textContent).toContain(
      "no rights to scale",
    );
    expect(status()).toBe("Desired replicas: 2");
  });

  it("send nothing after another StatefulSet is opened or the page is left", async () => {
    const view = render(stsScaler());
    await add();
    view.rerender(stsScaler({ name: "other" }));
    await wait(5000);
    await add();
    view.unmount();
    await wait(5000);
    expect(scaleSts).not.toHaveBeenCalled();
  });
});

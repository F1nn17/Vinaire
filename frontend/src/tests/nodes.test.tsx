import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import NodeDetailPage from "@/app/(shell)/nodes/detail/page";
import { DrainModal } from "@/components/nodes/DrainModal";
import { NodeMetaModal } from "@/components/nodes/NodeMetaModal";
import {
  cordonNode,
  deleteNode,
  drainNode,
  setNodeLabels,
  setNodeTaints,
  uncordonNode,
} from "@/lib/api/nodeActions";
import { button, click, fill, lastButton } from "./helpers";

const node = {
  name: "n1",
  status: "Ready",
  statusColor: "ok",
  unschedulable: false,
  roles: "worker",
  kubeletVersion: "v1",
  os: "linux",
  age: "1d",
  capacity: { cpu: "4", memory: "8Gi", pods: "110" },
  allocatable: { cpu: "4", memory: "8Gi", pods: "110" },
  labels: {},
  taints: [],
  conditions: [],
  pods: [],
};

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("name=n1"),
  useRouter: () => ({ push: vi.fn() }),
}));
vi.mock("@/components/metrics/MetricsPanel", () => ({
  MetricsPanel: () => null,
}));
vi.mock("@/components/editor/YamlPanel", () => ({ YamlPanel: () => null }));
vi.mock("@/lib/hooks/useWorkloads", () => ({
  useNode: () => ({ data: node, isLoading: false, mutate: vi.fn() }),
}));
vi.mock("swr", () => ({
  default: () => ({
    data: [
      { namespace: "app", name: "web", disposition: "evict" },
      { namespace: "app", name: "bare", disposition: "unmanaged" },
      { namespace: "app", name: "cache", disposition: "localdata" },
    ],
  }),
}));
vi.mock("@/lib/api/nodeActions", () => ({
  cordonNode: vi.fn(),
  uncordonNode: vi.fn(),
  deleteNode: vi.fn(),
  drainNode: vi.fn(),
  getDrainPlan: vi.fn(),
  setNodeLabels: vi.fn(),
  setNodeTaints: vi.fn(),
}));

beforeEach(() => {
  node.unschedulable = false;
  for (const f of [
    cordonNode,
    uncordonNode,
    deleteNode,
    setNodeLabels,
    setNodeTaints,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue(undefined as never);
  vi.mocked(drainNode)
    .mockReset()
    .mockResolvedValue({ evicted: 3, skipped: 0 } as never);
});

describe("cordoning a node", () => {
  it("asks first", async () => {
    render(<NodeDetailPage />);
    await click(button("Cordon"));
    expect(cordonNode).not.toHaveBeenCalled();
    await click(button("Cancel"));
    expect(cordonNode).not.toHaveBeenCalled();
    await click(button("Cordon"));
    await click(lastButton(/^(Cordon|Confirm)/));
    expect(cordonNode).toHaveBeenCalledExactlyOnceWith("n1");
  });

  // making a node schedulable again takes nothing away, so it has no confirmation
  it("is undone by one click", async () => {
    node.unschedulable = true;
    render(<NodeDetailPage />);
    expect(uncordonNode).not.toHaveBeenCalled();
    await click(button("Uncordon"));
    expect(uncordonNode).toHaveBeenCalledExactlyOnceWith("n1");
  });
});

describe("deleting a node", () => {
  it("needs the node's name typed", async () => {
    render(<NodeDetailPage />);
    await click(button("Delete node"));
    await click(lastButton(/^Delete/));
    expect(deleteNode).not.toHaveBeenCalled();
    fill(/to confirm/i, "n1");
    await click(lastButton(/^Delete/));
    expect(deleteNode).toHaveBeenCalledExactlyOnceWith("n1");
  });
});

describe("draining a node", () => {
  it("needs both consents and the name typed", async () => {
    render(<DrainModal node="n1" onClose={() => {}} onDone={() => {}} />);
    const typed = () =>
      fireEvent.change(screen.getByRole("textbox"), {
        target: { value: "n1" },
      });
    typed();
    await click(button("Drain"));
    expect(drainNode).not.toHaveBeenCalled();
    const [unmanaged, localData] = screen.getAllByRole("checkbox");
    await click(unmanaged);
    await click(button("Drain"));
    expect(drainNode).not.toHaveBeenCalled();
    await click(localData);
    await click(button("Drain"));
    expect(drainNode).toHaveBeenCalledExactlyOnceWith("n1", {
      evictUnmanaged: true,
      deleteLocalData: true,
    });
  });
});

describe("labels and taints", () => {
  it.each([
    ["labels", setNodeLabels, setNodeTaints],
    ["taints", setNodeTaints, setNodeLabels],
  ] as const)("%s are written only on Save", async (kind, call, other) => {
    render(
      <NodeMetaModal
        node="n1"
        kind={kind}
        labels={{ zone: "a" }}
        taints={[{ key: "gpu", value: "", effect: "NoSchedule" }]}
        onClose={() => {}}
        onSaved={() => {}}
      />,
    );
    await click(button("Cancel"));
    expect(call).not.toHaveBeenCalled();
    if (kind === "labels")
      fireEvent.change(screen.getByDisplayValue("a"), {
        target: { value: "b" },
      });
    await click(button(/^Save/));
    expect(call).toHaveBeenCalledOnce();
    expect(other).not.toHaveBeenCalled();
  });
});

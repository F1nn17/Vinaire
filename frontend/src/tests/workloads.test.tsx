import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { SWRConfig } from "swr";
import { beforeEach, describe, expect, it, vi } from "vitest";
import NamespaceDetailPage from "@/app/(shell)/namespaces/detail/page";
import DeploymentDetailPage from "@/app/(shell)/workloads/deployments/detail/page";
import PodDetailPage from "@/app/(shell)/workloads/pods/detail/page";
import StatefulSetDetailPage from "@/app/(shell)/workloads/statefulsets/detail/page";
import { ForwardPortModal } from "@/components/ui/ForwardPortModal";
import { BulkBar, type BulkKind } from "@/components/workloads/BulkActions";
import { DeleteWorkloadAction } from "@/components/workloads/DeleteWorkloadAction";
import { getPortForwardHosts, openPortForward } from "@/lib/api/portForward";
import {
  pauseDeploymentRollout,
  resumeDeploymentRollout,
  rollbackDeployment,
  scaleDeployment,
} from "@/lib/api/deploymentActions";
import { deleteNamespace } from "@/lib/api/namespaces";
import { deletePod } from "@/lib/api/podActions";
import { scaleStatefulSet } from "@/lib/api/statefulsetActions";
import {
  deleteDaemonSet,
  deleteIngress,
  deleteJob,
  deleteService,
  deleteStatefulSet,
} from "@/lib/api/workloadDelete";
import { button, click, fill, lastButton } from "./helpers";

vi.mock("@/lib/api/portForward", () => ({
  getPortForwardHosts: vi.fn(async () => ({ separateHosts: false })),
  openPortForward: vi.fn(),
}));

let hasController = true;
let paused = false;
let claims = "kept";
let stsReplicas = 1;
// what a refetch finds, when it differs from what the page shows
let stsFresh: number | undefined;

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("namespace=app&name=web"),
  useRouter: () => ({ push: vi.fn() }),
}));
vi.mock("@/components/workloads/WorkloadOverview", () => ({
  WorkloadOverview: () => null,
}));
vi.mock("@/components/editor/YamlPanel", () => ({ YamlPanel: () => null }));
vi.mock("@/components/metrics/MetricsPanel", () => ({
  MetricsPanel: () => null,
}));
vi.mock("@/components/workloads/ConfigRefs", () => ({
  ConfigRefs: () => null,
}));
vi.mock("@/app/(shell)/workloads/pods/detail/LogsTab", () => ({
  LogsTab: () => null,
}));
vi.mock("@/app/(shell)/workloads/pods/detail/TerminalTab", () => ({
  TerminalTab: () => <div>shell is open</div>,
}));
vi.mock("@/lib/hooks/useNamespaces", () => ({
  useNamespace: () => ({
    data: {
      name: "shop",
      status: "Active",
      statusColor: "ok",
      labels: {},
      quotas: [],
      limitRanges: [],
      counts: {},
    },
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/hooks/useWorkloads", () => ({
  useDeployment: () => ({
    data: {
      name: "web",
      namespace: "app",
      paused,
      readySummary: "1/1",
      statusColor: "ok",
      desiredReplicas: 1,
      revisions: [
        { revision: 1, current: false, image: "a:1", age: "1d" },
        { revision: 2, current: true, image: "a:2", age: "1d" },
      ],
    },
    mutate: vi.fn(async () => {}),
  }),
  useStatefulSet: () => {
    const data = {
      name: "web",
      namespace: "app",
      status: "1/1",
      statusColor: "ok",
      desiredReplicas: stsReplicas,
      scaleDownClaims: claims,
      labels: {},
      pods: [],
      events: [],
    };
    return {
      data,
      mutate: vi.fn(async () => ({
        ...data,
        desiredReplicas: stsFresh ?? data.desiredReplicas,
      })),
    };
  },
  usePod: () => ({
    data: {
      name: "web",
      namespace: "app",
      status: "Running",
      statusColor: "ok",
      hasController,
      diagnosis: [],
      labels: {},
      cpu: {},
      memory: {},
      containers: [],
      events: [],
      ports: [{ port: 80, name: "http", container: "c", protocol: "TCP" }],
    },
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/api/namespaces", () => ({ deleteNamespace: vi.fn() }));
vi.mock("@/lib/api/podActions", () => ({ deletePod: vi.fn() }));
vi.mock("@/lib/api/deploymentActions", () => ({
  deleteDeployment: vi.fn(),
  restartDeployment: vi.fn(),
  rollbackDeployment: vi.fn(),
  scaleDeployment: vi.fn(),
  pauseDeploymentRollout: vi.fn(),
  resumeDeploymentRollout: vi.fn(),
}));
vi.mock("@/lib/api/statefulsetActions", () => ({ scaleStatefulSet: vi.fn() }));
vi.mock("@/lib/api/workloadDelete", () => ({
  deleteStatefulSet: vi.fn(),
  deleteDaemonSet: vi.fn(),
  deleteJob: vi.fn(),
  deleteService: vi.fn(),
  deleteIngress: vi.fn(),
}));
vi.mock("@/lib/hooks/useClusters", () => ({
  useClusters: () => ({ data: [{ name: "c", default: true }] }),
}));

beforeEach(() => {
  hasController = true;
  paused = false;
  claims = "kept";
  stsReplicas = 1;
  stsFresh = undefined;
  for (const f of [
    deleteNamespace,
    deletePod,
    rollbackDeployment,
    scaleDeployment,
    pauseDeploymentRollout,
    resumeDeploymentRollout,
    scaleStatefulSet,
    deleteStatefulSet,
    deleteDaemonSet,
    deleteJob,
    deleteService,
    deleteIngress,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue(undefined as never);
});

describe("deleting a namespace", () => {
  it("needs its name typed", async () => {
    render(<NamespaceDetailPage />);
    await click(button(/^Delete namespace/));
    await click(lastButton("Delete namespace"));
    expect(deleteNamespace).not.toHaveBeenCalled();
    fill(/to confirm/i, "shop");
    await click(lastButton("Delete namespace"));
    expect(deleteNamespace).toHaveBeenCalledExactlyOnceWith("web");
  });
});

describe.each([
  [true, "Restart"],
  [false, "Delete"],
] as const)("a pod (with a controller: %s)", (controller, label) => {
  it(`${label} asks first`, async () => {
    hasController = controller;
    render(<PodDetailPage />);
    await click(button(label));
    await click(button("Cancel"));
    expect(deletePod).not.toHaveBeenCalled();
    await click(button(label));
    await click(lastButton(/^(Restart|Delete|Confirm)/));
    expect(deletePod).toHaveBeenCalledExactlyOnceWith("app", "web");
  });
});

describe("a deployment", () => {
  it("is scaled only on Apply", async () => {
    render(<DeploymentDetailPage />);
    await click(button("Scale"));
    await click(button("+"));
    expect(scaleDeployment).not.toHaveBeenCalled();
    await click(button("Apply"));
    expect(scaleDeployment).toHaveBeenCalledExactlyOnceWith("app", "web", 2);
  });

  // pausing and resuming a rollout have no confirmation (docs/ui-actions.md)
  it.each([
    [false, "Pause rollout", pauseDeploymentRollout],
    [true, "Resume rollout", resumeDeploymentRollout],
  ] as const)("paused %s: %s only on click", async (is, label, call) => {
    paused = is;
    render(<DeploymentDetailPage />);
    expect(call).not.toHaveBeenCalled();
    await click(button(label));
    expect(call).toHaveBeenCalledExactlyOnceWith("app", "web");
  });

  it("is rolled back only after a confirmation", async () => {
    render(<DeploymentDetailPage />);
    await click(screen.getAllByRole("button", { name: /^Revisions/ })[0]);
    await click(lastButton(/roll ?back/i));
    await click(button("Cancel"));
    expect(rollbackDeployment).not.toHaveBeenCalled();
    await click(lastButton(/roll ?back/i));
    await click(lastButton(/roll ?back|confirm/i));
    expect(rollbackDeployment).toHaveBeenCalledExactlyOnceWith("app", "web", 1);
  });
});

describe("a StatefulSet", () => {
  it("is scaled only on Apply", async () => {
    render(<StatefulSetDetailPage />);
    await click(button("Scale"));
    await click(button("+"));
    expect(scaleStatefulSet).not.toHaveBeenCalled();
    await click(button("Apply"));
    expect(scaleStatefulSet).toHaveBeenCalledExactlyOnceWith("app", "web", 2);
  });

  it.each([2, 0])(
    "asks before the Scale button removes pods and their claims (to %s)",
    async (to) => {
      claims = "deleted";
      stsReplicas = 3;
      render(<StatefulSetDetailPage />);
      const apply = async () => {
        await click(button("Scale"));
        fill("Replicas", String(to));
        await click(button("Apply"));
      };
      await apply();
      expect(screen.getByText(/will be deleted/)).toBeTruthy();
      await click(button("Cancel"));
      expect(scaleStatefulSet).not.toHaveBeenCalled();
      await apply();
      await click(button(`Scale to ${to}`));
      expect(scaleStatefulSet).toHaveBeenCalledExactlyOnceWith(
        "app",
        "web",
        to,
        true,
      );
    },
  );

  it("asks when the cluster has more replicas than the page showed", async () => {
    claims = "deleted";
    stsFresh = 5;
    render(<StatefulSetDetailPage />);
    await click(button("Scale"));
    await click(button("+"));
    await click(button("Apply"));
    expect(screen.getByText(/will be deleted/)).toBeTruthy();
    expect(scaleStatefulSet).not.toHaveBeenCalled();
  });

  it.each([
    ["deleted", 4],
    ["kept", 0],
    ["none", 0],
  ] as const)(
    "scales on Apply without a second question (claims %s, to %s)",
    async (c, to) => {
      claims = c;
      stsReplicas = 3;
      render(<StatefulSetDetailPage />);
      await click(button("Scale"));
      fill("Replicas", String(to));
      await click(button("Apply"));
      expect(scaleStatefulSet).toHaveBeenCalledExactlyOnceWith(
        "app",
        "web",
        to,
      );
    },
  );
});

describe.each([
  ["statefulsets", deleteStatefulSet],
  ["daemonsets", deleteDaemonSet],
  ["jobs", deleteJob],
] as const)("the Delete button of %s", (kind, call) => {
  it("asks first", async () => {
    render(<DeleteWorkloadAction kind={kind} namespace="app" name="web" />);
    await click(button("Delete"));
    await click(button("Cancel"));
    expect(call).not.toHaveBeenCalled();
    await click(button("Delete"));
    await click(lastButton("Delete"));
    expect(call).toHaveBeenCalledExactlyOnceWith("app", "web");
  });
});

describe.each([
  ["pods", deletePod],
  ["statefulsets", deleteStatefulSet],
  ["daemonsets", deleteDaemonSet],
  ["jobs", deleteJob],
  ["services", deleteService],
  ["ingresses", deleteIngress],
] as const)("deleting several %s", (kind, call) => {
  it("needs the number typed", async () => {
    render(
      <BulkBar
        kind={kind as BulkKind}
        items={[{ namespace: "app", name: "a" }]}
        onClear={() => {}}
        onFinished={() => {}}
      />,
    );
    await click(button("Delete"));
    await click(lastButton(/^Delete/));
    expect(call).not.toHaveBeenCalled();
    fireEvent.change(screen.getByRole("textbox"), { target: { value: "1" } });
    await click(lastButton(/^Delete/));
    expect(call).toHaveBeenCalledExactlyOnceWith("app", "a");
  });
});

// opening the tab starts a shell in the pod (docs/ui-actions.md)
describe("a shell in a pod", () => {
  it("starts only when the Terminal tab is opened", async () => {
    render(<PodDetailPage />);
    expect(screen.queryByText("shell is open")).toBeNull();
    await click(button("Terminal"));
    expect(screen.getByText("shell is open")).toBeTruthy();
  });
});

describe("forwarding a port", () => {
  const modal = () => (
    <SWRConfig value={{ provider: () => new Map() }}>
      <ForwardPortModal
        namespace="app"
        pod="web"
        ports={[{ port: 80, name: "http", container: "c", protocol: "TCP" }]}
        onClose={() => {}}
      />
    </SWRConfig>
  );
  const ready = () =>
    waitFor(() => expect(button(/forward|open/i).disabled).toBe(false));

  it("opens the proxied pod only on the button", async () => {
    const opened = vi.spyOn(window, "open").mockReturnValue(null);
    render(modal());
    await ready();
    expect(opened).not.toHaveBeenCalled();
    await click(button(/forward|open/i));
    expect(opened).toHaveBeenCalledOnce();
    expect(String(opened.mock.calls[0][0])).toContain("/proxy/c/app/web/80/");
    expect(openPortForward).not.toHaveBeenCalled();
  });

  it("posts the code from the new tab to the app's own host", async () => {
    vi.mocked(getPortForwardHosts).mockResolvedValueOnce({
      separateHosts: true,
    });
    vi.mocked(openPortForward).mockResolvedValueOnce({
      url: "https://abc.ports.example.test/_vinaire/handoff",
      code: "the-code",
    });
    const tab = {
      opener: window as unknown,
      document: document.implementation.createHTMLDocument(),
      close: vi.fn(),
    };
    const submit = vi
      .spyOn(HTMLFormElement.prototype, "submit")
      .mockImplementation(() => {});
    const opened = vi
      .spyOn(window, "open")
      .mockReturnValue(tab as unknown as Window);
    render(modal());
    await screen.findByText(/address of its own/);
    expect(openPortForward).not.toHaveBeenCalled();
    await click(button(/forward|open/i));
    // the address has no code in it, and the tab cannot reach back
    expect(opened.mock.calls[0][0]).toBe("about:blank");
    expect(tab.opener).toBeNull();
    expect(openPortForward).toHaveBeenCalledExactlyOnceWith({
      namespace: "app",
      pod: "web",
      port: 80,
      https: false,
    });
    await waitFor(() => expect(submit).toHaveBeenCalledOnce());
    const form = tab.document.querySelector("form")!;
    expect(form.method).toBe("post");
    expect(form.action).toBe("https://abc.ports.example.test/_vinaire/handoff");
    expect(form.querySelector<HTMLInputElement>("[name=code]")!.value).toBe(
      "the-code",
    );
    expect(
      tab.document.querySelector<HTMLMetaElement>("meta[name=referrer]")!
        .content,
    ).toBe("origin");
  });
});

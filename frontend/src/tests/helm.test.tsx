import { act, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import LoggingPage from "@/app/(shell)/logging/page";
import InstallPage from "@/app/(shell)/marketplace/install/page";
import MarketplacePage from "@/app/(shell)/marketplace/page";
import MetricsStackPage from "@/app/(shell)/metrics-stack/page";
import { DeleteInstanceModal } from "@/components/instances/DeleteInstanceModal";
import { RollbackModal } from "@/components/marketplace/RollbackModal";
import { UpgradeModal } from "@/components/marketplace/UpgradeModal";
import {
  cancelInstallJob,
  rollbackRelease,
  startInstallJob,
  uninstallRelease,
  upgradeRelease,
  type HelmRelease,
} from "@/lib/api/catalog";
import { deletePVC } from "@/lib/api/storage";
import { deleteStatefulSet } from "@/lib/api/workloadDelete";
import { ApiError } from "@/lib/api/http";
import { button, click, fill, lastButton } from "./helpers";

const release = {
  name: "db",
  namespace: "app",
  chart: "pg",
  chartVersion: "1.0.0",
  repo: "r",
  revision: 2,
  status: "deployed",
  updated: "2026-01-01T00:00:00Z",
} as HelmRelease;

let job: Record<string, unknown> | undefined;
let missing: unknown[] = [];

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("repo=r&chart=pg&tab=installed"),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}));
vi.mock("swr", () => ({
  default: (key: unknown) => {
    const name = Array.isArray(key) ? key[0] : null;
    if (name === "install-preflight")
      return { data: { missing, created: [], volumes: [] } };
    if (name === "install-job")
      return { data: job && { job }, mutate: vi.fn() };
    return { data: undefined, mutate: vi.fn() };
  },
}));
vi.mock("@/components/editor/YamlEditor", () => ({
  YamlEditor: () => null,
}));
vi.mock("@/components/marketplace/ChartIcon", () => ({
  ChartIcon: () => null,
}));
vi.mock("@/components/marketplace/RecipePanel", () => ({
  RecipePanel: () => null,
}));
vi.mock("@/components/marketplace/RequiredValues", () => ({
  RequiredValues: () => null,
}));
vi.mock("@/components/marketplace/InstallProgress", () => ({
  InstallProgress: ({ onCancel }: { onCancel: () => void }) => (
    <button type="button" onClick={onCancel}>
      Cancel install
    </button>
  ),
}));
vi.mock("@/app/(shell)/metrics-stack/Installer", () => ({
  Installer: () => null,
}));
vi.mock("@/app/(shell)/metrics-stack/StackSettingsPanel", () => ({
  StackSettingsPanel: () => null,
}));
vi.mock("@/lib/api/catalog", async (original) => ({
  ...(await original<typeof import("@/lib/api/catalog")>()),
  cancelInstallJob: vi.fn(),
  rollbackRelease: vi.fn(),
  startInstallJob: vi.fn(),
  uninstallRelease: vi.fn(),
  upgradeRelease: vi.fn(),
  getReleaseValues: vi.fn(async () => "a: 1"),
}));
vi.mock("@/lib/api/storage", () => ({ deletePVC: vi.fn() }));
vi.mock("@/lib/api/workloadDelete", () => ({ deleteStatefulSet: vi.fn() }));
vi.mock("@/lib/api/deploymentActions", () => ({ deleteDeployment: vi.fn() }));
vi.mock("@/lib/api/metricsStack", () => ({
  useMetricsStatus: () => ({
    data: {
      state: "prometheus-ready",
      managedByVinaire: true,
      release: "prometheus",
      prometheus: { namespace: "mon", service: "p", port: 80 },
    },
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/api/logging", () => ({
  useLoggingStatus: () => ({
    data: {
      state: "ready",
      managedByVinaire: true,
      loki: { namespace: "logs", service: "loki", port: 3100 },
    },
    mutate: vi.fn(),
  }),
  useLoggingPlan: () => ({ data: undefined }),
}));
vi.mock("@/lib/hooks/useNamespaces", () => ({
  useNamespaces: () => ({ data: [{ name: "app" }] }),
}));
vi.mock("@/lib/hooks/useWorkloads", () => ({
  useNodes: () => ({ data: [] }),
}));
vi.mock("@/lib/hooks/useCatalog", () => ({
  useCatalogRepos: () => ({ data: { repos: [{ name: "r" }] } }),
  useCatalogSearch: () => ({ data: undefined, isLoading: true }),
  useReleases: () => ({ data: [release], mutate: vi.fn() }),
  useReleaseHistory: () => ({
    data: [
      { ...release, revision: 1 },
      { ...release, revision: 2 },
    ],
  }),
  useChart: () => ({
    data: {
      repo: "r",
      name: "pg",
      version: "1.0.0",
      versions: [{ version: "1.0.0" }],
      values: "",
      description: "",
    },
  }),
}));

beforeEach(() => {
  job = undefined;
  missing = [];
  vi.mocked(uninstallRelease)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(rollbackRelease)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(upgradeRelease)
    .mockReset()
    .mockResolvedValue({ release } as never);
  vi.mocked(startInstallJob).mockReset().mockResolvedValue("j1");
  vi.mocked(cancelInstallJob).mockReset().mockResolvedValue(undefined);
  vi.mocked(deletePVC).mockReset().mockResolvedValue(undefined);
  vi.mocked(deleteStatefulSet).mockReset().mockResolvedValue(undefined);
});

describe("Helm releases", () => {
  it("uninstalls only after the release's name is typed", async () => {
    render(<MarketplacePage />);
    await click(button("Installed"));
    await click(button("Uninstall"));
    await click(lastButton("Uninstall"));
    await click(button("Cancel"));
    expect(uninstallRelease).not.toHaveBeenCalled();
    await click(button("Uninstall"));
    fill(/to confirm/i, "db");
    await click(lastButton("Uninstall"));
    expect(uninstallRelease).toHaveBeenCalledExactlyOnceWith("app", "db");
  });

  it("rolls back only to a picked revision, on the button", async () => {
    render(
      <RollbackModal release={release} onClose={() => {}} onDone={() => {}} />,
    );
    expect(button("Roll back").disabled).toBe(true);
    await click(screen.getByRole("radio"));
    expect(rollbackRelease).not.toHaveBeenCalled();
    await click(button("Roll back"));
    expect(rollbackRelease).toHaveBeenCalledExactlyOnceWith("app", "db", 1);
  });

  it("upgrades only on the button, with the values shown", async () => {
    render(
      <UpgradeModal release={release} onClose={() => {}} onDone={() => {}} />,
    );
    await act(async () => {});
    expect(upgradeRelease).not.toHaveBeenCalled();
    await click(button("Upgrade"));
    expect(upgradeRelease).toHaveBeenCalledExactlyOnceWith("app", "db", {
      repo: "r",
      chart: "pg",
      version: undefined,
      values: "a: 1",
      wait: false,
    });
  });
});

describe("installing a chart", () => {
  it("starts only on Install", async () => {
    render(<InstallPage />);
    expect(startInstallJob).not.toHaveBeenCalled();
    await click(button("Install"));
    expect(startInstallJob).toHaveBeenCalledOnce();
    expect(vi.mocked(startInstallJob).mock.calls[0][0]).toMatchObject({
      repo: "r",
      chart: "pg",
      release: "pg",
      namespace: "pg",
    });
  });

  it("can't start while a permission is missing", async () => {
    missing = [{ verbs: ["create"], resource: "secrets", group: "" }];
    render(<InstallPage />);
    expect(button("Install").disabled).toBe(true);
    await click(button("Install"));
    expect(startInstallJob).not.toHaveBeenCalled();
  });

  it("rolls a failed install back only when asked", async () => {
    job = { stage: "failed", error: "boom", canRollBack: true };
    render(<InstallPage />);
    // the job exists once the install was started
    await click(button("Install"));
    expect(cancelInstallJob).not.toHaveBeenCalled();
    await click(button("Roll back what was created"));
    expect(cancelInstallJob).toHaveBeenCalledExactlyOnceWith("j1");
  });
});

describe.each([
  [
    "metrics",
    MetricsStackPage,
    "Remove the metrics stack",
    "remove metrics",
    [["mon", "prometheus"]],
  ],
  [
    "logs",
    LoggingPage,
    "Remove the logs stack",
    "remove logs",
    [
      ["logs", "alloy"],
      ["logs", "loki"],
    ],
  ],
] as const)("removing the %s stack", (_, Page, open, phrase, calls) => {
  it("needs the phrase typed", async () => {
    render(<Page />);
    await click(button(open));
    await click(lastButton("Remove"));
    expect(uninstallRelease).not.toHaveBeenCalled();
    fill(/to confirm/i, phrase);
    await click(lastButton("Remove"));
    expect(vi.mocked(uninstallRelease).mock.calls).toEqual(calls);
  });
});

describe("deleting an instance", () => {
  it("needs the name typed, and keeps a claim unless it is ticked", async () => {
    const instance = {
      namespace: "app",
      name: "db",
      origin: "image" as const,
      system: false,
      stays: 2,
      parts: [
        { kind: "StatefulSet", name: "db", fate: "removed" as const },
        {
          kind: "PersistentVolumeClaim",
          name: "data-db-0",
          fate: "stays" as const,
        },
        {
          kind: "PersistentVolumeClaim",
          name: "logs-db-0",
          fate: "stays" as const,
        },
      ],
    };
    render(
      <DeleteInstanceModal
        instance={instance}
        onClose={() => {}}
        onDone={() => {}}
      />,
    );
    await click(button("Delete"));
    expect(deleteStatefulSet).not.toHaveBeenCalled();
    await click(screen.getAllByRole("checkbox")[0]);
    fill(/to confirm/i, "db");
    await click(button("Delete"));
    expect(deleteStatefulSet).toHaveBeenCalledExactlyOnceWith("app", "db");
    expect(deletePVC).toHaveBeenCalledExactlyOnceWith("app", "data-db-0");
    expect(uninstallRelease).not.toHaveBeenCalled();
  });
});

// A change the server refuses because it deletes volume claims is sent again
// only after the person said yes.
const claimRefusal = () =>
  new ApiError(409, "refused", {
    claimDeletion: {
      statefulSets: [{ namespace: "app", name: "db", replicas: 1 }],
    },
  });

describe("a Helm change that deletes volume claims", () => {
  it("upgrades only after a yes", async () => {
    vi.mocked(upgradeRelease).mockRejectedValueOnce(claimRefusal());
    render(
      <UpgradeModal release={release} onClose={() => {}} onDone={() => {}} />,
    );
    await act(async () => {});
    await click(button("Upgrade"));
    expect(screen.getByText(/will be deleted/)).toBeTruthy();
    await click(button("Cancel"));
    expect(upgradeRelease).toHaveBeenCalledOnce();
    expect(vi.mocked(upgradeRelease).mock.calls[0][2]).not.toHaveProperty(
      "confirmClaimDeletion",
    );
    vi.mocked(upgradeRelease).mockRejectedValueOnce(claimRefusal());
    await click(button("Upgrade"));
    await click(button("Upgrade and delete the claims"));
    expect(vi.mocked(upgradeRelease).mock.calls.at(-1)?.[2]).toMatchObject({
      confirmClaimDeletion: true,
    });
  });

  it("rolls back only after a yes", async () => {
    vi.mocked(rollbackRelease).mockRejectedValueOnce(claimRefusal());
    render(
      <RollbackModal release={release} onClose={() => {}} onDone={() => {}} />,
    );
    await click(screen.getByRole("radio"));
    await click(button("Roll back"));
    expect(rollbackRelease).toHaveBeenCalledExactlyOnceWith("app", "db", 1);
    await click(button("Roll back and delete the claims"));
    expect(rollbackRelease).toHaveBeenLastCalledWith("app", "db", 1, true);
  });
});

// Phase 172: a delete the server refuses because volume claims go with it.
describe("removing what takes its volume claims along", () => {
  const refusal = () =>
    new ApiError(409, "refused", {
      claimDeletion: {
        statefulSets: [
          { namespace: "app", name: "db", replicas: 1, removed: true },
        ],
      },
    });

  it("uninstalls a release only after a second yes", async () => {
    vi.mocked(uninstallRelease).mockRejectedValueOnce(refusal());
    render(<MarketplacePage />);
    await click(button("Installed"));
    await click(button("Uninstall"));
    fill(/to confirm/i, "db");
    await click(lastButton("Uninstall"));
    expect(screen.getByText(/whenDeleted: Delete/)).toBeTruthy();
    expect(uninstallRelease).toHaveBeenCalledExactlyOnceWith("app", "db");
    await click(lastButton("Uninstall"));
    expect(uninstallRelease).toHaveBeenLastCalledWith("app", "db", true);
  });

  it("deletes nothing, claims included, after a no", async () => {
    vi.mocked(deleteStatefulSet).mockRejectedValueOnce(refusal());
    render(
      <DeleteInstanceModal
        instance={{
          namespace: "app",
          name: "db",
          origin: "image" as const,
          system: false,
          stays: 1,
          parts: [
            { kind: "StatefulSet", name: "db", fate: "removed" as const },
            {
              kind: "PersistentVolumeClaim",
              name: "data-db-0",
              fate: "stays" as const,
            },
          ],
        }}
        onClose={() => {}}
        onDone={() => {}}
      />,
    );
    await click(screen.getAllByRole("checkbox")[0]);
    fill(/to confirm/i, "db");
    await click(button("Delete"));
    expect(screen.getByText(/whenDeleted: Delete/)).toBeTruthy();
    await click(lastButton("Cancel"));
    expect(deleteStatefulSet).toHaveBeenCalledExactlyOnceWith("app", "db");
    expect(deletePVC).not.toHaveBeenCalled();
  });
});

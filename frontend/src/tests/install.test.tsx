import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import ImagePage from "@/app/(shell)/marketplace/image/page";
import { KeycloakInstall } from "@/app/(shell)/settings/KeycloakInstall";
import { KeycloakThemeInstall } from "@/app/(shell)/settings/KeycloakThemeInstall";
import { Installer } from "@/app/(shell)/metrics-stack/Installer";
import { StackSettingsPanel } from "@/app/(shell)/metrics-stack/StackSettingsPanel";
import { ExporterInstall } from "@/components/dashboards/ExporterInstall";
import { startInstallJob, upgradeRelease } from "@/lib/api/catalog";
import { createResource, updateResource } from "@/lib/api/resources";
import { button, click, fill } from "./helpers";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}));
vi.mock("swr", () => ({
  useSWRConfig: () => ({ mutate: vi.fn() }),
  default: (key: unknown) => ({
    data:
      key === "detected-apps-for-theme"
        ? {
            apps: [
              {
                id: "keycloak",
                instances: [
                  { namespace: "kc", name: "keycloak", kind: "StatefulSet" },
                ],
              },
            ],
          }
        : Array.isArray(key) && key[0] === "kc-tags"
          ? { tags: [{ name: "26.2.5" }] }
          : undefined,
    mutate: vi.fn(async () => {}),
  }),
}));
vi.mock("@/lib/api/catalog", async (original) => ({
  ...(await original<typeof import("@/lib/api/catalog")>()),
  startInstallJob: vi.fn(),
  upgradeRelease: vi.fn(),
  getReleaseValues: vi.fn(async () => ""),
}));
vi.mock("@/lib/api/http", async (original) => ({
  ...(await original<typeof import("@/lib/api/http")>()),
  apiFetch: vi.fn(async () => ({
    steps: [{ repo: "r", chart: "c", version: "1" }],
  })),
}));
vi.mock("@/lib/api/metricsStack", () => ({
  useMetricsStatus: () => ({ data: undefined }),
  useMetricsPlan: () => ({
    data: {
      steps: [
        {
          repo: "r",
          chart: "prometheus",
          version: "1",
          release: "prometheus",
          namespace: "monitoring",
          title: "Prometheus",
          values: "",
        },
      ],
      warnings: [],
      notes: [],
    },
  }),
}));
vi.mock("@/lib/api/allResources", () => ({
  useResourceTable: () => ({
    data: { rows: [{ name: "db", namespace: "app" }] },
    isLoading: false,
  }),
  getResourceObject: vi.fn(async () => ({ yaml: "metadata:\n  uid: u1\n" })),
}));
vi.mock("@/lib/hooks/useSecrets", () => ({
  useSecrets: () => ({
    data: [{ name: "db", keys: [{ label: "password" }] }],
    isLoading: false,
  }),
}));
vi.mock("@/lib/api/keycloak", () => ({
  useKeycloakStatus: () => ({ data: {} }),
}));
vi.mock("@/lib/api/imageTags", () => ({
  getImageTags: vi.fn(async () => ({ tags: [{ name: "1.0" }] })),
}));
vi.mock("@/lib/api/resources", () => ({
  createResource: vi.fn(),
  updateResource: vi.fn(),
  dryRunResource: vi.fn(async () => ({ resourceVersion: "1" })),
}));
vi.mock("@/lib/values/secretHelpers", () => ({
  ensureNamespace: vi.fn(async () => false),
  randomPassword: () => "canary-generated",
}));
vi.mock("@/lib/keycloakThemeMount", () => ({
  themeMounted: () => false,
  withThemeMounted: () => ({ ok: true, changed: true, yaml: "kind: x" }),
}));

beforeEach(() => {
  for (const f of [
    startInstallJob,
    upgradeRelease,
    createResource,
    updateResource,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue("j1" as never);
});

describe("the metrics stack", () => {
  it("is installed only on Install", async () => {
    render(
      <Installer
        metricsServer={false}
        onRunning={() => {}}
        onFinished={() => {}}
      />,
    );
    expect(startInstallJob).not.toHaveBeenCalled();
    await click(button("Install"));
    expect(startInstallJob).toHaveBeenCalledOnce();
  });

  it("is upgraded only on Save", async () => {
    render(
      <StackSettingsPanel
        namespace="monitoring"
        release="prometheus"
        profile="standard"
        hasAlertmanager={false}
        onSaved={() => {}}
      />,
    );
    await click(button("Change…"));
    expect(upgradeRelease).not.toHaveBeenCalled();
    await click(button("Save"));
    expect(upgradeRelease).toHaveBeenCalledOnce();
  });
});

describe("an exporter", () => {
  it("is installed only on its button, without the password", async () => {
    render(
      <ExporterInstall
        app={
          {
            id: "postgresql",
            title: "PostgreSQL",
            instances: [{ namespace: "app", name: "db", kind: "StatefulSet" }],
          } as never
        }
      />,
    );
    expect(startInstallJob).not.toHaveBeenCalled();
    await click(button("Install the exporter"));
    expect(startInstallJob).toHaveBeenCalledOnce();
    expect(
      JSON.stringify(vi.mocked(startInstallJob).mock.calls[0]),
    ).not.toContain("canary");
  });
});

describe("installing from an image", () => {
  it("creates objects only on the button", async () => {
    render(<ImagePage />);
    await click(screen.getAllByRole("button", { name: /PostgreSQL/ })[0]);
    fireEvent.change(screen.getAllByLabelText(/^name/i)[0], {
      target: { value: "db" },
    });
    expect(createResource).not.toHaveBeenCalled();
    await click(button(/^(Install|Create)/));
    expect(createResource).toHaveBeenCalled();
  });
});

describe("Keycloak in the cluster", () => {
  it("is installed only on the button", async () => {
    render(<KeycloakInstall onReady={() => {}} />);
    fill("Keycloak address", "kc.example.com");
    expect(createResource).not.toHaveBeenCalled();
    await click(button(/^Install/));
    expect(createResource).toHaveBeenCalled();
  });

  it("gets the theme only on the button", async () => {
    render(<KeycloakThemeInstall />);
    expect(createResource).not.toHaveBeenCalled();
    await click(button("Add the theme to this Keycloak"));
    expect(createResource).toHaveBeenCalled();
    expect(updateResource).toHaveBeenCalledOnce();
    expect(screen.getByText("The theme is mounted")).toBeTruthy();
  });
});

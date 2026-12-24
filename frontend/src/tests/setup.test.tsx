import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { KeycloakLook } from "@/app/(shell)/settings/KeycloakLook";
import { KeycloakSetup } from "@/app/(shell)/settings/KeycloakSetup";
import { DiscoveredPanel } from "@/components/clusters/wizard/DiscoveredPanel";
import { UserMenu } from "@/components/layout/UserMenu";
import { PublishServiceModal } from "@/components/network/PublishServiceModal";
import { CreateProjectModal } from "@/components/projects/CreateProjectModal";
import { SecretKeyModal } from "@/components/secrets/SecretKeyModal";
import { logout } from "@/lib/api/auth";
import { addDiscoveredCluster } from "@/lib/api/clusters";
import { applyKeycloakLoginTheme, setupKeycloak } from "@/lib/api/keycloak";
import { createProject } from "@/lib/api/projects";
import { createResource } from "@/lib/api/resources";
import { revealSecretKey } from "@/lib/api/secrets";
import { setSecretKeys } from "@/lib/values/loginHints";
import { button, click, fill } from "./helpers";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}));
vi.mock("swr", () => ({
  default: (key: unknown) => ({
    data:
      key === "cluster-discover"
        ? {
            available: true,
            searchedPaths: ["~/.kube/config"],
            unreadable: [],
            listeningApis: [],
            candidates: [
              {
                id: "c1",
                name: "local",
                server: "https://127.0.0.1:6443",
                type: "k3s",
                reachable: true,
                source: "~/.kube/config",
              },
            ],
          }
        : key === "detected-apps-for-look"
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
          : undefined,
    mutate: vi.fn(async () => {}),
  }),
}));
vi.mock("@/app/(shell)/settings/GroupRoles", () => ({
  GroupRoles: () => null,
}));
vi.mock("@/app/(shell)/settings/SessionsList", () => ({
  SessionsList: () => null,
}));
vi.mock("@/app/(shell)/settings/KeycloakThemeInstall", () => ({
  KeycloakThemeInstall: () => null,
  KEYS: { StatefulSet: "apps/v1/statefulsets" },
  mountTheme: vi.fn(),
  writeConfigMap: vi.fn(),
}));
vi.mock("@/app/(shell)/settings/KeycloakInstall", () => ({
  KeycloakInstall: () => null,
}));
vi.mock("@/lib/keycloakThemeMount", () => ({ themeMounted: () => true }));
vi.mock("@/lib/keycloakPick", () => ({
  pickKeycloak: (found: unknown[]) => ({ target: found[0], choices: [] }),
}));
vi.mock("@/lib/api/keycloak", () => ({
  applyKeycloakLoginTheme: vi.fn(),
  getKeycloakThemeCheck: vi.fn(async () => ({ active: true })),
  setupKeycloak: vi.fn(),
  disableKeycloak: vi.fn(),
  setKeycloakTokenLogin: vi.fn(),
  useWhoAmI: () => ({ data: { username: "me" } }),
  useKeycloakThemeCheck: () => ({
    data: { active: false, checked: true, themes: [] },
    isLoading: false,
    mutate: vi.fn(),
  }),
  useKeycloakStatus: () => ({
    data: { available: true, configured: false, brokerAvailable: true },
    mutate: vi.fn(async () => {}),
  }),
}));
vi.mock("@/lib/api/clusters", () => ({
  addDiscoveredCluster: vi.fn(),
  discoverClusters: vi.fn(),
}));
vi.mock("@/lib/api/auth", () => ({ logout: vi.fn() }));
vi.mock("@/lib/hooks/useAuth", () => ({
  useAuth: () => ({ data: { authenticated: true, username: "me" } }),
  useCurrentUser: () => ({ data: { authenticated: true, username: "me" } }),
}));
vi.mock("@/lib/api/projects", async (original) => ({
  ...(await original<typeof import("@/lib/api/projects")>()),
  createProject: vi.fn(async () => []),
}));
vi.mock("@/lib/hooks/useNamespaces", () => ({
  useNamespaces: () => ({ data: [] }),
}));
vi.mock("@/lib/api/allResources", () => ({
  getResourceObject: vi.fn(async () => ({
    yaml: "spec:\n  selector:\n    app: db\n  ports:\n    - port: 5432\n",
  })),
}));
vi.mock("@/lib/api/resources", () => ({ createResource: vi.fn() }));
vi.mock("@/lib/api/secrets", () => ({ revealSecretKey: vi.fn() }));
vi.mock("@/lib/values/loginHints", () => ({ setSecretKeys: vi.fn() }));

beforeEach(() => {
  for (const f of [
    logout,
    addDiscoveredCluster,
    applyKeycloakLoginTheme,
    setupKeycloak,
    createProject,
    createResource,
    revealSecretKey,
    setSecretKeys,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue([] as never);
});

describe("Keycloak", () => {
  it("is set up only on the form's button", async () => {
    vi.mocked(setupKeycloak).mockResolvedValue({ steps: [] } as never);
    render(<KeycloakSetup />);
    fill("Keycloak URL", "https://kc.example.com");
    fill("Administrator password", "canary-admin");
    fill("User name", "first");
    fill("E-mail", "first@example.com");
    fill("User password", "canary-first-user");
    expect(setupKeycloak).not.toHaveBeenCalled();
    const submit = document.querySelector('button[type="submit"]')!;
    await click(submit);
    expect(setupKeycloak).toHaveBeenCalledOnce();
  });

  it("reads the generated password and switches the look only on click", async () => {
    vi.mocked(revealSecretKey).mockResolvedValue("canary-generated");
    vi.mocked(applyKeycloakLoginTheme).mockResolvedValue({
      status: "done",
    } as never);
    render(<KeycloakLook />);
    expect(revealSecretKey).not.toHaveBeenCalled();
    await click(button("Use the password Vinaire generated"));
    expect(revealSecretKey).toHaveBeenCalledExactlyOnceWith(
      "kc",
      "keycloak",
      "admin-password",
    );
    expect(applyKeycloakLoginTheme).not.toHaveBeenCalled();
    await click(button("Update the look of the sign-in page"));
    expect(applyKeycloakLoginTheme).toHaveBeenCalledExactlyOnceWith({
      adminUser: "admin",
      adminPassword: "canary-generated",
    });
  });
});

describe("a discovered cluster", () => {
  it("is added only from its own step", async () => {
    render(
      <DiscoveredPanel
        onAdded={() => {}}
        onClose={() => {}}
        onSwitch={() => {}}
      />,
    );
    await click(button("Add"));
    expect(addDiscoveredCluster).not.toHaveBeenCalled();
    await click(button("Add cluster"));
    expect(addDiscoveredCluster).toHaveBeenCalledOnce();
  });
});

describe("publishing a Service", () => {
  it("creates the new Service only on Publish", async () => {
    render(
      <PublishServiceModal
        services={[]}
        initial={{ namespace: "app", name: "db" }}
        onClose={() => {}}
        onCreated={() => {}}
      />,
    );
    await screen.findByText(/5432\/TCP/);
    expect(createResource).not.toHaveBeenCalled();
    await click(button("Publish"));
    expect(createResource).toHaveBeenCalledOnce();
    expect(vi.mocked(createResource).mock.calls[0][0]).toContain("NodePort");
  });
});

describe("a new project", () => {
  it("is created only on its button", async () => {
    render(<CreateProjectModal onClose={() => {}} onCreated={() => {}} />);
    fill("Project name", "shop");
    fill("New namespaces", "shop-dev");
    expect(createProject).not.toHaveBeenCalled();
    await click(button(/^Create/));
    expect(createProject).toHaveBeenCalledOnce();
  });
});

describe("a key added to a Secret", () => {
  it("is written only on the button", async () => {
    render(
      <SecretKeyModal
        namespace="app"
        name="db"
        existing={[]}
        onClose={() => {}}
        onSaved={() => {}}
      />,
    );
    await click(button("password"));
    fill(/^Value/, "canary-value");
    expect(setSecretKeys).not.toHaveBeenCalled();
    await click(button("Save"));
    expect(setSecretKeys).toHaveBeenCalledExactlyOnceWith("app", "db", {
      password: "canary-value",
    });
  });
});

describe("signing out", () => {
  it("happens only from the open menu", async () => {
    render(<UserMenu />);
    expect(logout).not.toHaveBeenCalled();
    await click(screen.getAllByRole("button")[0]);
    await click(button(/sign out|log out/i));
    expect(logout).toHaveBeenCalledOnce();
  });
});

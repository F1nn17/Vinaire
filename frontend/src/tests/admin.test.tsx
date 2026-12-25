import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import ClustersPage from "@/app/(shell)/clusters/page";
import { KeycloakSetup } from "@/app/(shell)/settings/KeycloakSetup";
import { BackupsModal } from "@/components/instances/BackupsModal";
import { UpgradeInstanceModal } from "@/components/instances/UpgradeInstanceModal";
import { TokenPanel } from "@/components/clusters/wizard/TokenPanel";
import { KubeconfigPanel } from "@/components/clusters/wizard/KubeconfigPanel";
import {
  createBackup,
  deleteBackup,
  restoreDump,
  restoreSnapshot,
} from "@/lib/api/backups";
import {
  addCluster,
  importKubeconfig,
  removeCluster,
  rotateClusterCredentials,
  setClusterType,
} from "@/lib/api/clusters";
import { upgradeInstance } from "@/lib/api/instances";
import { disableKeycloak, setKeycloakTokenLogin } from "@/lib/api/keycloak";
import { button, click, fill, lastButton } from "./helpers";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}));
vi.mock("@/app/(shell)/settings/KeycloakLook", () => ({
  KeycloakLook: () => null,
}));
vi.mock("@/app/(shell)/settings/GroupRoles", () => ({
  GroupRoles: () => null,
}));
vi.mock("@/app/(shell)/settings/SessionsList", () => ({
  SessionsList: () => null,
}));
vi.mock("@/components/clusters/AddClusterWizard", () => ({
  AddClusterWizard: () => null,
}));
vi.mock("@/lib/api/keycloak", () => ({
  disableKeycloak: vi.fn(),
  setKeycloakTokenLogin: vi.fn(),
  setupKeycloak: vi.fn(),
  useKeycloakStatus: () => ({
    data: {
      available: true,
      active: true,
      configured: true,
      tokenLogin: true,
      issuer: "https://kc/realms/v",
      clientId: "v",
      redirectUrl: "u",
    },
    mutate: vi.fn(async () => {}),
  }),
}));
vi.mock("@/lib/hooks/useClusters", () => ({
  useClusters: () => ({
    data: [
      {
        name: "lab",
        server: "https://lab:6443",
        type: "k3s",
        removable: true,
        rotatable: true,
        reachable: true,
        origin: "token",
      },
    ],
    mutate: vi.fn(async () => {}),
  }),
}));
vi.mock("@/lib/api/clusters", () => ({
  addCluster: vi.fn(),
  importKubeconfig: vi.fn(),
  previewKubeconfig: vi.fn(async () => ({
    contexts: ["a"],
    context: "a",
    server: "https://a",
    credentialKind: "token",
  })),
  removeCluster: vi.fn(),
  rotateClusterCredentials: vi.fn(),
  setClusterType: vi.fn(),
}));
const backupList = vi.hoisted(() => ({
  items: [] as Record<string, unknown>[],
}));
vi.mock("@/lib/api/backups", () => ({
  createBackup: vi.fn(),
  deleteBackup: vi.fn(),
  restoreDump: vi.fn(),
  restoreSnapshot: vi.fn(),
  useBackupConfig: () => ({
    data: { snapshots: { available: true, classes: [] }, s3Targets: [] },
  }),
  useBackups: () => ({
    data: { backups: backupList.items },
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/api/instances", () => ({ upgradeInstance: vi.fn() }));
vi.mock("@/lib/api/imageTags", () => ({
  getImageTags: vi.fn(async () => ({ tags: [] })),
}));

const snapshot = {
  kind: "snapshot",
  name: "snap1",
  state: "ready",
  claim: "data",
};

beforeEach(() => {
  backupList.items = [snapshot];
  for (const f of [
    createBackup,
    deleteBackup,
    restoreDump,
    restoreSnapshot,
    addCluster,
    importKubeconfig,
    removeCluster,
    rotateClusterCredentials,
    setClusterType,
    upgradeInstance,
    disableKeycloak,
    setKeycloakTokenLogin,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue({ created: ["x"] } as never);
});

const instance = {
  namespace: "app",
  name: "db",
  origin: "image" as const,
  app: "nginx",
  image: "nginx:1.26",
  system: false,
  stays: 0,
  parts: [],
};

describe("Vinaire's clusters", () => {
  it("removes one only when confirmed", async () => {
    render(<ClustersPage />);
    await click(button("Remove"));
    await click(button("Cancel"));
    expect(removeCluster).not.toHaveBeenCalled();
    await click(button("Remove"));
    await click(lastButton("Remove"));
    expect(removeCluster).toHaveBeenCalledExactlyOnceWith("lab");
  });

  it("replaces a token only on the button", async () => {
    render(<ClustersPage />);
    await click(button("Replace token"));
    expect(lastButton("Replace token").disabled).toBe(true);
    fireEvent.change(screen.getAllByRole("textbox").at(-1)!, {
      target: { value: " new " },
    });
    expect(rotateClusterCredentials).not.toHaveBeenCalled();
    await click(lastButton("Replace token"));
    expect(rotateClusterCredentials).toHaveBeenCalledExactlyOnceWith(
      "lab",
      "new",
    );
  });

  it("changes a type when one is picked", async () => {
    render(<ClustersPage />);
    expect(setClusterType).not.toHaveBeenCalled();
    await act(async () => {
      fireEvent.change(screen.getByRole("combobox"), {
        target: { value: "kubeadm" },
      });
    });
    expect(setClusterType).toHaveBeenCalledExactlyOnceWith("lab", "kubeadm");
  });

  it("adds one by token only on the button, and drops the token", async () => {
    render(<TokenPanel onAdded={() => {}} onClose={() => {}} />);
    fill(/^name/i, "lab2");
    fill("Server URL", "https://x:6443");
    fill("ServiceAccount token", "canary-token");
    expect(addCluster).not.toHaveBeenCalled();
    await click(button(/add cluster/i));
    expect(addCluster).toHaveBeenCalledOnce();
    expect(
      (screen.getByLabelText("ServiceAccount token") as HTMLTextAreaElement)
        .value,
    ).toBe("");
  });

  it("imports a kubeconfig only after it was checked and named", async () => {
    render(<KubeconfigPanel onAdded={() => {}} onClose={() => {}} />);
    fill("Kubeconfig", "apiVersion: v1");
    await click(button("Check"));
    expect(importKubeconfig).not.toHaveBeenCalled();
    fill(/^name/i, "lab3");
    await click(button("Add cluster"));
    expect(importKubeconfig).toHaveBeenCalledOnce();
  });
});

describe("Keycloak sign-in", () => {
  it("is turned off only after the word is typed", async () => {
    render(<KeycloakSetup />);
    await click(button("Turn Keycloak sign-in off"));
    await click(button("Turn off"));
    expect(disableKeycloak).not.toHaveBeenCalled();
    fill(/to confirm/i, "keycloak");
    await click(button("Turn off"));
    expect(disableKeycloak).toHaveBeenCalledOnce();
  });

  // the server refuses it while OIDC is off
  it("changes token sign-in only after it is confirmed", async () => {
    render(<KeycloakSetup />);
    const box = () =>
      screen.getByLabelText(
        "Also allow signing in with a pasted token",
      ) as HTMLInputElement;
    await click(box());
    expect(setKeycloakTokenLogin).not.toHaveBeenCalled();
    await click(button("Cancel"));
    expect(setKeycloakTokenLogin).not.toHaveBeenCalled();
    expect(box().checked).toBe(true);

    await click(box());
    await click(button("Forbid token sign-in"));
    expect(setKeycloakTokenLogin).toHaveBeenCalledExactlyOnceWith(false);
  });

  it("keeps a failed token sign-in change in the dialog", async () => {
    vi.mocked(setKeycloakTokenLogin).mockRejectedValue(new Error("refused"));
    render(<KeycloakSetup />);
    await click(
      screen.getByLabelText("Also allow signing in with a pasted token"),
    );
    await click(button("Forbid token sign-in"));
    expect(screen.getByRole("dialog").textContent).toContain("refused");
  });
});

describe("backups of an instance", () => {
  const open = () =>
    render(<BackupsModal instance={instance} onClose={() => {}} />);

  it("are made only on the button", async () => {
    open();
    expect(createBackup).not.toHaveBeenCalled();
    await click(button("Back up now"));
    expect(createBackup).toHaveBeenCalledExactlyOnceWith("app", "db", {
      kind: "dump",
      target: "pvc",
      size: "5Gi",
    });
  });

  it("load a dump only after the instance's name is typed", async () => {
    open();
    fill("Instance the dump came from", "old");
    await click(button("Load the dump"));
    expect(restoreDump).not.toHaveBeenCalled();
    fill(/to confirm/i, "db");
    await click(button("Load the dump"));
    expect(restoreDump).toHaveBeenCalledExactlyOnceWith("app", "db", {
      source: "old",
    });
  });

  it("restore a snapshot only with a new claim's name", async () => {
    const prompt = vi.spyOn(window, "prompt").mockReturnValue(null);
    open();
    await click(button("Restore to a new claim"));
    expect(restoreSnapshot).not.toHaveBeenCalled();
    prompt.mockReturnValue("data-copy");
    await click(button("Restore to a new claim"));
    expect(restoreSnapshot).toHaveBeenCalledExactlyOnceWith("app", "db", {
      snapshot: "snap1",
      claim: "data-copy",
    });
  });

  it("delete nothing on the Delete button alone", async () => {
    open();
    await click(button("Delete"));
    expect(deleteBackup).not.toHaveBeenCalled();
    await click(button("Cancel"));
    expect(deleteBackup).not.toHaveBeenCalled();
  });

  it("delete a snapshot only after its name is typed", async () => {
    open();
    await click(button("Delete"));
    expect(screen.getByRole("dialog", { name: /snapshot/i })).toBeTruthy();
    expect(lastButton("Delete snapshot").disabled).toBe(true);
    const type = (value: string) =>
      fireEvent.change(
        within(screen.getAllByRole("dialog").at(-1)!).getByLabelText(
          /to confirm/i,
        ),
        { target: { value } },
      );
    type("snap");
    await click(lastButton("Delete snapshot"));
    expect(deleteBackup).not.toHaveBeenCalled();
    type("snap1");
    await click(lastButton("Delete snapshot"));
    expect(deleteBackup).toHaveBeenCalledExactlyOnceWith(
      "app",
      "snapshot",
      "snap1",
    );
  });

  it.each([
    ["cronjob", undefined, "Delete schedule", /no longer be created/],
    ["job", undefined, "Delete Job", /already written stays/],
    ["job", "restore", "Delete Job", /partly restored/],
  ])(
    "delete a %s (%s) only after it is confirmed",
    async (kind, role, confirm, says) => {
      backupList.items = [{ kind, role, name: "b1", state: "ok" }];
      open();
      await click(button("Delete"));
      expect(deleteBackup).not.toHaveBeenCalled();
      expect(screen.getAllByRole("dialog").at(-1)!.textContent).toMatch(says);
      await click(button(confirm));
      expect(deleteBackup).toHaveBeenCalledExactlyOnceWith("app", kind, "b1");
    },
  );

  it("hold the button while deleting and keep an error in the dialog", async () => {
    backupList.items = [{ kind: "job", name: "b1", state: "ok" }];
    let fail!: (e: Error) => void;
    vi.mocked(deleteBackup).mockReturnValue(
      new Promise<void>((_, reject) => (fail = reject)),
    );
    open();
    await click(button("Delete"));
    await click(button("Delete Job"));
    expect(button("Working…").disabled).toBe(true);
    expect(button("Cancel").disabled).toBe(true);
    await act(async () => fail(new Error("forbidden")));
    expect(screen.getAllByRole("dialog").at(-1)!.textContent).toContain(
      "forbidden",
    );
    expect(button("Delete Job").disabled).toBe(false);
  });
});

describe("changing an instance's version", () => {
  it("needs the name typed, and a major change accepted", async () => {
    render(
      <UpgradeInstanceModal
        instance={instance}
        onClose={() => {}}
        onDone={() => {}}
      />,
    );
    fill("New tag", "2.0");
    fill(/to confirm/i, "db");
    await click(button("Change version"));
    expect(upgradeInstance).not.toHaveBeenCalled();
    await click(screen.getByRole("checkbox"));
    await click(button("Change version"));
    expect(upgradeInstance).toHaveBeenCalledExactlyOnceWith("app", "db", {
      tag: "2.0",
      acceptMajor: true,
      revert: false,
    });
  });
});

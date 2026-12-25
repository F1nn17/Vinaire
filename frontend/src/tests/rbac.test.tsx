import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import AccessControlPage from "@/app/(shell)/access-control/page";
import ProjectDetailPage from "@/app/(shell)/projects/detail/page";
import { GroupRoles } from "@/app/(shell)/settings/GroupRoles";
import { BindingModal } from "@/components/rbac/BindingModal";
import { saveGroupRoles } from "@/lib/api/keycloak";
import { addProjectMember, removeMemberGrants } from "@/lib/api/projects";
import {
  createBinding,
  deleteClusterRoleBinding,
  deleteRoleBinding,
} from "@/lib/api/rbacActions";
import { button, click, fill, lastButton } from "./helpers";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams("name=shop"),
  useRouter: () => ({ push: vi.fn(), replace: vi.fn() }),
}));
vi.mock("@/components/ui/NamespaceSelect", () => ({
  NamespaceSelect: () => null,
}));
vi.mock("@/lib/api/rbacActions", () => ({
  createBinding: vi.fn(),
  deleteRoleBinding: vi.fn(),
  deleteClusterRoleBinding: vi.fn(),
  isProtectedBinding: () => false,
}));
vi.mock("@/lib/api/keycloak", () => ({
  saveGroupRoles: vi.fn(),
  useGroupRoles: () => ({
    data: {
      available: true,
      claim: "groups",
      roles: ["reader", "viewer"],
      rules: [{ group: "ops", role: "reader" }],
    },
    mutate: vi.fn(),
  }),
}));
vi.mock("@/lib/hooks/useRBAC", () => {
  const list = (data: unknown[]) => () => ({
    data,
    isLoading: false,
    mutate: vi.fn(),
  });
  const binding = (name: string, namespace?: string) => ({
    id: name,
    name,
    namespace,
    role: "view",
    subjects: "alice",
    age: "1d",
  });
  return {
    useRoles: list([]),
    useClusterRoles: list([]),
    useRoleBindings: list([binding("rb1", "app")]),
    useClusterRoleBindings: list([binding("crb1")]),
    useServiceAccounts: list([]),
    useRBACSummary: list([]),
  };
});
vi.mock("@/lib/api/projects", async (original) => ({
  ...(await original<typeof import("@/lib/api/projects")>()),
  addProjectMember: vi.fn(async () => []),
  removeMemberGrants: vi.fn(async () => []),
  setNamespaceProject: vi.fn(),
  useProject: () => ({
    data: {
      name: "shop",
      namespaces: [{ name: "a", pods: 1, quota: [], age: "1d", href: "#" }],
      members: [
        {
          kind: "User",
          name: "bob",
          grants: [
            {
              namespace: "a",
              binding: "g1",
              roleKind: "ClusterRole",
              roleName: "edit",
            },
          ],
        },
      ],
      membersKnown: true,
    },
    mutate: vi.fn(),
  }),
}));

beforeEach(() => {
  vi.mocked(createBinding)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(deleteRoleBinding)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(deleteClusterRoleBinding)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(saveGroupRoles)
    .mockReset()
    .mockResolvedValue({ rules: [] } as never);
  vi.mocked(addProjectMember).mockClear();
  vi.mocked(removeMemberGrants).mockClear();
});

describe("giving a role", () => {
  it("binds only on Bind, with what was chosen", async () => {
    render(
      <BindingModal
        defaultScope="namespace"
        defaultNamespace="app"
        onClose={() => {}}
        onCreated={() => {}}
      />,
    );
    expect(button("Bind").disabled).toBe(true);
    fill("Role", "view");
    fill("Subject name", "me");
    fill("Subject namespace", "app");
    expect(createBinding).not.toHaveBeenCalled();
    await click(button("Bind"));
    expect(createBinding).toHaveBeenCalledExactlyOnceWith({
      scope: "namespace",
      namespace: "app",
      roleKind: "ClusterRole",
      roleName: "view",
      subjects: [{ kind: "ServiceAccount", name: "me", namespace: "app" }],
      confirmName: undefined,
    });
  });

  it("needs the role's name typed for a cluster-wide grant", async () => {
    render(
      <BindingModal
        defaultScope="cluster"
        onClose={() => {}}
        onCreated={() => {}}
      />,
    );
    fill("Role", "cluster-admin");
    fill("Subject name", "me");
    fill("Subject namespace", "app");
    fill("Confirm role name", "cluster");
    await click(button("Bind"));
    expect(createBinding).not.toHaveBeenCalled();
    fill("Confirm role name", "cluster-admin");
    await click(button("Bind"));
    expect(createBinding).toHaveBeenCalledOnce();
  });
});

describe.each([
  ["RoleBindings", "rb1", deleteRoleBinding, ["app", "rb1"]],
  ["ClusterRoleBindings", "crb1", deleteClusterRoleBinding, ["crb1"]],
] as const)("removing from %s", (tab, name, call, args) => {
  it("needs the binding's name typed", async () => {
    render(<AccessControlPage />);
    await click(button(tab));
    await click(button(/^Remove binding/));
    expect(lastButton("Remove").disabled).toBe(true);
    await click(lastButton("Remove"));
    await click(button("Cancel"));
    expect(call).not.toHaveBeenCalled();

    await click(button(/^Remove binding/));
    fill(/to confirm/i, name);
    await click(lastButton("Remove"));
    expect(call).toHaveBeenCalledExactlyOnceWith(...args);
  });
});

describe("a project's members", () => {
  it("are added only on the button, to every namespace", async () => {
    render(<ProjectDetailPage />);
    await click(button("Add a member"));
    expect(button("Add to shop").disabled).toBe(true);
    fill("Member name", "carol");
    expect(addProjectMember).not.toHaveBeenCalled();
    await click(button("Add to shop"));
    expect(addProjectMember).toHaveBeenCalledExactlyOnceWith(
      ["a"],
      { kind: "User", name: "carol", namespace: undefined },
      "edit",
      expect.any(Function),
    );
  });

  it("lose access only after Remove access is confirmed", async () => {
    render(<ProjectDetailPage />);
    await click(button("Remove access"));
    expect(removeMemberGrants).not.toHaveBeenCalled();
    await click(button("Cancel"));
    expect(removeMemberGrants).not.toHaveBeenCalled();
    await click(button("Remove access"));
    await click(lastButton("Remove access"));
    expect(removeMemberGrants).toHaveBeenCalledOnce();
  });

  it("keep a failed removal in the dialog", async () => {
    vi.mocked(removeMemberGrants).mockResolvedValueOnce([
      { what: "edit in a", ok: false, error: "forbidden" },
    ]);
    render(<ProjectDetailPage />);
    await click(button("Remove access"));
    await click(lastButton("Remove access"));
    expect(screen.getByRole("dialog").textContent).toContain("forbidden");
  });
});

describe("groups become roles", () => {
  it("are saved only after Save rules is confirmed, as shown", async () => {
    render(<GroupRoles />);
    fill("Role", "viewer");
    await click(button("Save rules"));
    expect(saveGroupRoles).not.toHaveBeenCalled();
    await click(button("Cancel"));
    expect(saveGroupRoles).not.toHaveBeenCalled();
    await click(button("Save rules"));
    await click(lastButton("Save rules"));
    expect(saveGroupRoles).toHaveBeenCalledExactlyOnceWith([
      { group: "ops", role: "viewer" },
    ]);
    expect(await screen.findByText(/Saved/)).toBeTruthy();
  });

  it("keep a failed save in the dialog", async () => {
    vi.mocked(saveGroupRoles).mockRejectedValue(new Error("refused"));
    render(<GroupRoles />);
    await click(button("Save rules"));
    await click(lastButton("Save rules"));
    expect(screen.getByRole("dialog").textContent).toContain("refused");
  });
});

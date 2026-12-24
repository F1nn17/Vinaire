import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { BulkBar } from "@/components/workloads/BulkActions";
import { DeletePVCModal } from "@/components/storage/DeletePVCModal";
import { DeleteSecretModal } from "@/components/secrets/DeleteSecretModal";
import { deleteSecret } from "@/lib/api/secrets";
import { deletePVC } from "@/lib/api/storage";
import {
  deleteDeployment,
  restartDeployment,
} from "@/lib/api/deploymentActions";

vi.mock("@/lib/api/secrets", () => ({ deleteSecret: vi.fn() }));
vi.mock("@/lib/api/storage", () => ({ deletePVC: vi.fn() }));
vi.mock("@/lib/api/deploymentActions", () => ({
  deleteDeployment: vi.fn(),
  restartDeployment: vi.fn(),
}));

const button = (name: string) =>
  screen.getByRole("button", { name }) as HTMLButtonElement;
const type = (value: string) =>
  fireEvent.change(screen.getByRole("textbox"), { target: { value } });

beforeEach(() => {
  vi.mocked(deleteSecret).mockReset().mockResolvedValue(undefined);
  vi.mocked(deletePVC).mockReset().mockResolvedValue(undefined);
  vi.mocked(deleteDeployment).mockReset().mockResolvedValue(undefined);
  vi.mocked(restartDeployment).mockReset().mockResolvedValue(undefined);
});

describe.each([
  ["Secret", DeleteSecretModal, deleteSecret],
  ["volume claim", DeletePVCModal, deletePVC],
] as const)("deleting a %s", (_, Modal, call) => {
  it("needs the exact name typed", async () => {
    const deleted = vi.fn();
    render(
      <Modal
        namespace="app"
        name="db"
        onClose={() => {}}
        onDeleted={deleted}
      />,
    );
    expect(button("Delete").disabled).toBe(true);
    type("d");
    fireEvent.keyDown(screen.getByRole("textbox"), { key: "Enter" });
    fireEvent.click(button("Delete"));
    expect(call).not.toHaveBeenCalled();

    type("db");
    fireEvent.click(button("Delete"));
    await waitFor(() => expect(deleted).toHaveBeenCalled());
    expect(call).toHaveBeenCalledExactlyOnceWith("app", "db");
  });

  it("shows why it failed and does not report success", async () => {
    vi.mocked(call).mockRejectedValue(new Error("forbidden by RBAC"));
    const deleted = vi.fn();
    render(
      <Modal
        namespace="app"
        name="db"
        onClose={() => {}}
        onDeleted={deleted}
      />,
    );
    type("db");
    fireEvent.click(button("Delete"));
    expect(await screen.findByText(/forbidden by RBAC/)).toBeTruthy();
    expect(deleted).not.toHaveBeenCalled();
  });
});

const items = [
  { namespace: "app", name: "web" },
  { namespace: "app", name: "api" },
];

function bulk() {
  render(
    <BulkBar
      kind="deployments"
      items={items}
      onClear={() => {}}
      onFinished={() => {}}
    />,
  );
}

// the last button of that name is the window's own; the first is the bar's
const inWindow = (name: RegExp) =>
  screen.getAllByRole("button", { name }).at(-1) as HTMLButtonElement;

describe("restart and delete of several deployments", () => {
  it("restarts nothing until confirmed, and nothing when cancelled", async () => {
    bulk();
    fireEvent.click(button("Restart"));
    expect(restartDeployment).not.toHaveBeenCalled();
    fireEvent.click(button("Cancel"));
    expect(restartDeployment).not.toHaveBeenCalled();

    fireEvent.click(button("Restart"));
    fireEvent.click(inWindow(/^Restart/));
    await waitFor(() => expect(restartDeployment).toHaveBeenCalledTimes(2));
    expect(deleteDeployment).not.toHaveBeenCalled();
  });

  it("deletes only after the number of objects is typed", async () => {
    bulk();
    fireEvent.click(button("Delete"));
    expect(inWindow(/^Delete/).disabled).toBe(true);
    type("1");
    fireEvent.click(inWindow(/^Delete/));
    expect(deleteDeployment).not.toHaveBeenCalled();

    type("2");
    fireEvent.click(inWindow(/^Delete/));
    await waitFor(() => expect(deleteDeployment).toHaveBeenCalledTimes(2));
    expect(deleteDeployment).toHaveBeenCalledWith("app", "web");
    expect(deleteDeployment).toHaveBeenCalledWith("app", "api");
  });
});

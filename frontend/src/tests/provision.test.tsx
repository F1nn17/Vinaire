import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { SshPanel } from "@/components/clusters/wizard/SshPanel";
import { AddNodeModal } from "@/components/nodes/AddNodeModal";
import { ResetServerModal } from "@/components/ssh/ResetServerModal";
import { startClusterSsh } from "@/lib/api/clusters";
import { startProvision, startReset } from "@/lib/api/provision";
import { button, click, fill } from "./helpers";

const key = { keyType: "ssh-ed25519", fingerprint: "SHA256:abc" };

vi.mock("swr", () => ({ default: () => ({ data: undefined }) }));
vi.mock("@/lib/api/provision", () => ({
  fetchHostKey: vi.fn(async () => key),
  startProvision: vi.fn(async () => ({ jobId: "j" })),
  startReset: vi.fn(async () => ({ jobId: "j" })),
  getProvisionJob: vi.fn(),
  provisionStreamUrl: () => "ws://x",
  useProvisionDefaults: () => ({ data: undefined }),
  useProvisionOptions: () => ({ data: undefined }),
}));
vi.mock("@/lib/api/clusters", () => ({
  fetchClusterHostKey: vi.fn(async () => key),
  startClusterSsh: vi.fn(async () => ({ jobId: "j" })),
  getSshDefaults: vi.fn(),
}));
vi.mock("@/lib/provisionWatch", () => ({
  watchProvisionJob: () => () => {},
}));
vi.mock("@/lib/hooks/useClusters", () => ({
  useClusters: () => ({ data: [] }),
}));
class FakeSocket {
  onmessage = null;
  onclose = null;
}
beforeEach(() => {
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.mocked(startProvision).mockClear();
  vi.mocked(startReset).mockClear();
  vi.mocked(startClusterSsh).mockClear();
});

// the SSH login fields, shared by the three dialogs
function login() {
  fill("Host / IP", "10.0.0.9");
  fireEvent.click(screen.getByLabelText("Password"));
  const secret = document.querySelector<HTMLInputElement>(
    'input[id$="-password"]',
  )!;
  fireEvent.change(secret, { target: { value: "canary-password" } });
}

describe("adding a node", () => {
  it("starts only after the server's key is confirmed", async () => {
    render(<AddNodeModal onClose={() => {}} onFinished={() => {}} />);
    login();
    fill("Join token", "tok");
    fill("Cluster API address", "https://10.0.0.1:6443");
    await click(button("Continue"));
    await click(button("Add node"));
    expect(startProvision).not.toHaveBeenCalled();
    await click(screen.getByRole("checkbox"));
    await click(button("Add node"));
    expect(startProvision).toHaveBeenCalledOnce();
    expect(vi.mocked(startProvision).mock.calls[0][0].node).toMatchObject({
      host: "10.0.0.9",
      hostKeyFingerprint: "SHA256:abc",
    });
  });
});

describe("resetting a server", () => {
  it("needs the key confirmed and the address typed", async () => {
    render(
      <ResetServerModal
        provider="k3s"
        host=""
        port="22"
        username="root"
        onClose={() => {}}
      />,
    );
    login();
    await click(button("Continue"));
    await click(screen.getByRole("checkbox"));
    fill("Confirm server address", "10.0.0.8");
    await click(button("Reset server"));
    expect(startReset).not.toHaveBeenCalled();
    fill("Confirm server address", "10.0.0.9");
    await click(button("Reset server"));
    expect(startReset).toHaveBeenCalledOnce();
    expect(vi.mocked(startReset).mock.calls[0][0].confirmHost).toBe("10.0.0.9");
  });
});

describe("a cluster over SSH", () => {
  it("is created only after the server's key is confirmed", async () => {
    render(
      <SshPanel
        mode="create"
        onAdded={() => {}}
        onClose={() => {}}
        onAddNodes={() => {}}
      />,
    );
    fill(/^name/i, "lab");
    login();
    await click(button("Continue"));
    await click(button("Create cluster"));
    expect(startClusterSsh).not.toHaveBeenCalled();
    await click(screen.getByRole("checkbox"));
    await click(button("Create cluster"));
    expect(startClusterSsh).toHaveBeenCalledOnce();
  });
});

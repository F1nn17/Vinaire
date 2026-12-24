import { act, fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import NodeTerminalPage from "@/app/(shell)/nodes/terminal/page";

vi.mock("swr", () => ({
  default: () => ({
    data: {
      enabled: true,
      nodes: [{ node: "n1", address: "10.0.0.1", controlPlane: true }],
    },
  }),
}));
vi.mock("@/lib/api/nodeTerminal", () => ({
  getNodeTerminal: vi.fn(),
  fetchNodeHostKey: vi.fn(async () => ({
    address: "10.0.0.1:22",
    keyType: "ssh-ed25519",
    fingerprint: "SHA256:abc",
  })),
}));
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    loadAddon() {}
    open() {}
    attachCustomKeyEventHandler() {}
    focus() {}
    write() {}
    dispose() {}
    onData() {
      return { dispose() {} };
    }
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit() {}
  },
}));

class FakeSocket {
  static OPEN = 1;
  static all: FakeSocket[] = [];
  readyState = 0;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onmessage: (() => void) | null = null;
  constructor(readonly url: string) {
    FakeSocket.all.push(this);
  }
  send(data: string) {
    this.sent.push(data);
  }
  close() {}
}

beforeEach(() => {
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
});

// Everything the mounted React tree holds: each component's props and hooks (state, refs, effects).
function heldByReact(container: HTMLElement, needle: string): boolean {
  const root = Object.entries(container).find(([k]) =>
    k.startsWith("__reactContainer"),
  )![1] as { stateNode: { current: unknown } };
  const seen = new Set<unknown>();
  // no depth limit: a component's hooks are a linked list, one level per hook. React's own back links are
  // skipped (`_owner`, `alternate`, `return`): they lead to the previous render, not to what is held now.
  const holds = (v: unknown): boolean => {
    if (typeof v === "string") return v.includes(needle);
    if (!v || typeof v !== "object" || v instanceof Node || seen.has(v))
      return false;
    seen.add(v);
    return Object.entries(v).some(
      ([k, x]) =>
        !k.startsWith("_") && k !== "alternate" && k !== "return" && holds(x),
    );
  };
  const walk = (fiber: Record<string, unknown> | null): boolean =>
    !!fiber &&
    (holds(fiber.memoizedProps) ||
      holds(fiber.memoizedState) ||
      walk(fiber.child as Record<string, unknown> | null) ||
      walk(fiber.sibling as Record<string, unknown> | null));
  return walk(root.stateNode.current as Record<string, unknown>);
}

const click = async (name: string) => {
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name }));
  });
};

async function fill(secret: string, method: "password" | "key") {
  const view = render(<NodeTerminalPage />);
  fireEvent.change(screen.getByLabelText("Username"), {
    target: { value: "root" },
  });
  fireEvent.change(screen.getByLabelText("Sign in with"), {
    target: { value: method },
  });
  fireEvent.change(
    screen.getByLabelText(method === "password" ? "Password" : "Private key"),
    { target: { value: secret } },
  );
  await click("Check server key");
  return view;
}

describe("the node terminal's login", () => {
  it.each(["password", "key"] as const)(
    "is sent once and no longer held by the page (%s)",
    async (method) => {
      const secret = `canary-${method}-material`;
      const { container } = await fill(secret, method);
      // the check itself can see the secret while it is still in the form
      expect(heldByReact(container, secret)).toBe(true);

      await click("The key matches — connect");
      const [socket] = FakeSocket.all;
      expect(socket.url).not.toContain(secret);
      socket.readyState = FakeSocket.OPEN;
      act(() => socket.onopen!());

      expect(socket.sent).toHaveLength(1);
      expect(socket.sent[0]).toContain(secret);
      // a re-render, so that React drops what the previous one held
      act(() => socket.onclose!());
      expect(screen.getByText("The session has ended.")).toBeTruthy();
      expect(heldByReact(container, secret)).toBe(false);
      // and a socket opening again has nothing to send
      act(() => socket.onopen!());
      expect(socket.sent).toHaveLength(1);
    },
  );

  it("is dropped when the socket closes without opening", async () => {
    await fill("canary-never-sent", "password");
    await click("The key matches — connect");
    const [socket] = FakeSocket.all;
    act(() => socket.onclose!());
    socket.readyState = FakeSocket.OPEN;
    act(() => socket.onopen!());
    expect(socket.sent).toHaveLength(0);
  });

  it("is not sent before the server's key was confirmed", async () => {
    await fill("canary", "password");
    fireEvent.change(screen.getByLabelText("SSH port"), {
      target: { value: "2222" },
    });
    expect(
      screen.queryByRole("button", { name: "The key matches — connect" }),
    ).toBeNull();
    expect(FakeSocket.all).toHaveLength(0);
  });
});

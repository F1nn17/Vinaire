import { act, fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SecretsPage from "@/app/(shell)/secrets/page";
import { revealSecretKey } from "@/lib/api/secrets";

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(),
}));
vi.mock("@/components/ui/NamespaceSelect", () => ({
  NamespaceSelect: () => null,
}));
vi.mock("@/components/secrets/LoginHint", () => ({ LoginHint: () => null }));
vi.mock("@/components/editor/CreateResourceModal", () => ({
  CreateResourceModal: () => null,
}));
vi.mock("@/lib/api/secrets", () => ({ revealSecretKey: vi.fn() }));
vi.mock("@/lib/hooks/useSecrets", () => {
  const secret = (name: string) => ({
    id: `app/${name}`,
    name,
    namespace: "app",
    type: "Opaque",
    age: "1d",
    keys: [{ id: `app/${name}/password`, label: "password" }],
  });
  const data = [secret("db"), secret("cache")];
  return { useSecrets: () => ({ data, isLoading: false, mutate: vi.fn() }) };
});

const value = "canary-secret-value";
const show = () => screen.getByRole("button", { name: "Show" });

beforeEach(() => {
  vi.mocked(revealSecretKey).mockReset().mockResolvedValue(value);
});

async function reveal() {
  await act(async () => {
    fireEvent.click(show());
  });
}

describe("revealing a Secret", () => {
  it("fetches a value only when asked, and Hide removes it", async () => {
    render(<SecretsPage />);
    expect(revealSecretKey).not.toHaveBeenCalled();
    await reveal();
    expect(revealSecretKey).toHaveBeenCalledExactlyOnceWith(
      "app",
      "db",
      "password",
    );
    expect(screen.getByText(value)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Hide" }));
    expect(screen.queryByText(value)).toBeNull();
  });

  it("hides it after 30 seconds", async () => {
    vi.useFakeTimers();
    render(<SecretsPage />);
    await reveal();
    expect(screen.getByText(value)).toBeTruthy();
    act(() => {
      vi.advanceTimersByTime(30_000);
    });
    expect(screen.queryByText(value)).toBeNull();
  });

  it("hides it when the tab is hidden or another Secret is picked", async () => {
    render(<SecretsPage />);
    await reveal();
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(screen.queryByText(value)).toBeNull();
    hidden.mockReturnValue(false);

    await reveal();
    fireEvent.click(screen.getByText("cache"));
    expect(screen.queryByText(value)).toBeNull();
  });
});

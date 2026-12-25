import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { CommandPalette } from "@/components/layout/CommandPalette";

let answer = { results: [], skipped: [] as string[] };
vi.mock("next/navigation", () => ({ useRouter: () => ({ push: vi.fn() }) }));
vi.mock("@/lib/hooks/useSearch", () => ({
  useSearch: () => ({ data: answer, error: undefined, isLoading: false }),
}));

describe("a partial search answer", () => {
  it("names the kinds that were not searched, and only then", () => {
    answer = { results: [], skipped: ["Secret", "ConfigMap"] };
    const view = render(<CommandPalette onClose={() => {}} />);
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "web" },
    });
    expect(screen.getByRole("status").textContent).toContain(
      "Secret, ConfigMap",
    );
    expect(screen.queryByText(/No matches/)).toBeNull();

    answer = { results: [], skipped: [] };
    view.unmount();
    render(<CommandPalette onClose={() => {}} />);
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "web" },
    });
    expect(screen.queryByRole("status")).toBeNull();
    expect(screen.getByText(/No matches/)).toBeTruthy();
  });
});

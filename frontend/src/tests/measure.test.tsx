import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { MeasureUsage } from "@/components/storage/MeasureUsage";
import { measurePVC } from "@/lib/api/storage";

vi.mock("@/lib/api/storage", () => ({ measurePVC: vi.fn() }));

describe("measuring a volume claim", () => {
  it("runs a command in a pod only on a click, once per click", async () => {
    let finish: (v: never) => void = () => {};
    vi.mocked(measurePVC).mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    render(<MeasureUsage namespace="app" name="data" />);
    expect(measurePVC).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Measure" }));
    const busy = screen.getByRole("button") as HTMLButtonElement;
    expect(busy.disabled).toBe(true);
    fireEvent.click(busy);
    expect(measurePVC).toHaveBeenCalledExactlyOnceWith("app", "data");

    finish({ used: "1 GiB", capacity: "2 GiB", pct: 50 } as never);
    expect(await screen.findByText(/1 GiB \/ 2 GiB/)).toBeTruthy();
  });
});

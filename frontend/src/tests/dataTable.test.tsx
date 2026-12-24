import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DataTable } from "@/components/ui/DataTable";

describe("a table's actions column", () => {
  // It has no header. It was read as "hidden" from an empty URL, so the buttons
  // in it (remove a cluster, sync an application) never appeared.
  it("is shown, and is not in the Columns menu", () => {
    render(
      <DataTable
        columns={[
          { header: "Name", width: "1fr", render: (r: string) => r },
          {
            header: "",
            width: "1fr",
            render: () => <button type="button">Remove</button>,
          },
        ]}
        rows={["a"]}
        rowKey={(r) => r}
      />,
    );
    expect(screen.getByRole("button", { name: "Remove" })).toBeTruthy();
    expect(screen.getAllByRole("checkbox", { hidden: true })).toHaveLength(1);
  });
});

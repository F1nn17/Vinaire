import { act, fireEvent, screen } from "@testing-library/react";

// Small shortcuts for the screen tests of actions (docs/ui-actions.md).
export const button = (name: string | RegExp) =>
  screen.getByRole("button", { name }) as HTMLButtonElement;

// the last button of that name: a dialog's own, when the screen behind it has one too
export const lastButton = (name: string | RegExp) =>
  screen.getAllByRole("button", { name }).at(-1) as HTMLButtonElement;

export const click = async (element: Element) => {
  await act(async () => {
    fireEvent.click(element);
  });
};

export const fill = (label: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });

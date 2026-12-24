"use client";

import {
  useEffect,
  useId,
  useRef,
  useState,
  type MouseEventHandler,
  type ReactNode,
} from "react";

// The overlay of every dialog (Roadmap Phase 145): it says that it is a dialog and what it is called,
// takes the focus when it opens, keeps Tab inside, closes on Escape and gives the focus back to
// whatever had it before. The card inside stays the caller's; its title carries data-dialog-title.

// the open dialogs, the last one on top: only that one answers Escape and Tab
const stack: HTMLElement[] = [];

const focusable =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

export function Dialog({
  onClose,
  className,
  onClick,
  label,
  children,
}: {
  // left out while the dialog may not be closed (a request is running)
  onClose?: () => void;
  className: string;
  onClick?: MouseEventHandler<HTMLDivElement>;
  // the name of a dialog that shows no title
  label?: string;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const titleId = useId();
  // read while rendering: an autoFocus inside moves the focus before any effect runs
  const [opener] = useState(() =>
    typeof document === "undefined" ? null : document.activeElement,
  );
  const close = useRef(onClose);
  useEffect(() => {
    close.current = onClose;
  });

  // the title can appear after the first render (a dialog that loads first)
  useEffect(() => {
    const root = ref.current!;
    const title = root.querySelector("[data-dialog-title]");
    if (!title) return;
    if (!title.id) title.id = titleId;
    root.setAttribute("aria-labelledby", title.id);
  });

  useEffect(() => {
    const root = ref.current!;
    stack.push(root);
    if (!root.contains(document.activeElement)) {
      (root.querySelector<HTMLElement>(focusable) ?? root).focus();
    }

    function key(e: KeyboardEvent) {
      // an editor or a terminal inside that used the key keeps it
      if (stack.at(-1) !== root || e.defaultPrevented) return;
      if (e.key === "Escape") {
        e.preventDefault();
        close.current?.();
      }
      if (e.key !== "Tab") return;
      const items = [...root.querySelectorAll<HTMLElement>(focusable)].filter(
        // a dialog on top of this one is a child of it: it handles its own
        (el) => el.closest('[role="dialog"]') === root,
      );
      const at = items.indexOf(document.activeElement as HTMLElement);
      const next = e.shiftKey
        ? at <= 0 && items.at(-1)
        : (at === -1 || at === items.length - 1) && items[0];
      if (next) {
        e.preventDefault();
        next.focus();
      }
    }

    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("keydown", key);
      stack.splice(stack.indexOf(root), 1);
      // after React has removed the node; a re-run of the effect keeps it, and the focus
      queueMicrotask(() => {
        if (
          !root.isConnected &&
          opener instanceof HTMLElement &&
          opener.isConnected
        )
          opener.focus();
      });
    };
  }, [opener]);

  return (
    <div
      ref={ref}
      role="dialog"
      aria-modal="true"
      aria-label={label}
      tabIndex={-1}
      className={className}
      onClick={onClick}
    >
      {children}
    </div>
  );
}

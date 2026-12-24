"use client";

export function Code({ children }: { children: string }) {
  return (
    <pre
      tabIndex={0} // it scrolls sideways: reachable from the keyboard
      className="mt-1.5 overflow-auto rounded-md bg-surface-2 p-2.5 font-mono text-[11px] text-foreground"
    >
      {children}
    </pre>
  );
}

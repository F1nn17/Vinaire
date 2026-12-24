"use client";

import { useEffect, useRef } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { buildStreamURL } from "@/lib/api/wsUrl";
import { isPasteShortcut } from "@/lib/terminalKeys";
import { terminalThemes } from "@/lib/theme";

// The open shell. `login` is sent once, as the first message on the socket (never in the URL), and is
// not kept by the page after that.
export function NodeShell({
  login,
  onClosed,
}: {
  login: object;
  onClosed: () => void;
}) {
  const containerRef = useRef<HTMLDivElement>(null);
  const loginRef = useRef<object | null>(login);
  const closedRef = useRef(onClosed);
  useEffect(() => {
    closedRef.current = onClosed;
  }, [onClosed]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const term = new Terminal({
      fontFamily: "var(--font-mono), ui-monospace, monospace",
      fontSize: 12,
      theme:
        terminalThemes[
          document.documentElement.getAttribute("data-theme") === "light"
            ? "light"
            : "dark"
        ],
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);
    term.attachCustomKeyEventHandler((e) => !isPasteShortcut(e));
    fit.fit();

    const ws = new WebSocket(buildStreamURL("/api/v1/nodes/terminal/session"));
    const send = (message: object) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(message));
    };
    ws.onopen = () => {
      if (!loginRef.current) return;
      send({ ...loginRef.current, cols: term.cols, rows: term.rows });
      loginRef.current = null;
      term.focus();
    };
    ws.onmessage = (event) => {
      if (typeof event.data === "string") term.write(event.data);
    };
    ws.onclose = () => closedRef.current();
    const data = term.onData((d) => send({ type: "stdin", data: d }));
    const resize = new ResizeObserver(() => {
      fit.fit();
      send({ type: "resize", cols: term.cols, rows: term.rows });
    });
    resize.observe(el);
    return () => {
      ws.onclose = null;
      data.dispose();
      resize.disconnect();
      ws.close();
      term.dispose();
    };
  }, []);

  return (
    <div
      ref={containerRef}
      className="h-[520px] rounded-[10px] border border-border bg-code-bg p-2"
    />
  );
}

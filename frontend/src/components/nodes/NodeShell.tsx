"use client";

import { useEffect, useRef } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { buildStreamURL } from "@/lib/api/wsUrl";
import { isPasteShortcut } from "@/lib/terminalKeys";
import { terminalThemes } from "@/lib/theme";

// The open shell. The login is taken from the page when the socket opens, sent once as the first message
// (never in the URL) and kept by nobody after that: `takeLogin` hands it over one time only.
export function NodeShell({
  takeLogin,
  onClosed,
}: {
  takeLogin: () => object | null;
  onClosed: () => void;
}) {
  const containerRef = useRef<HTMLDivElement>(null);
  const takeRef = useRef(takeLogin);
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
      const login = takeRef.current();
      if (!login) return;
      send({ ...login, cols: term.cols, rows: term.rows });
      term.focus();
    };
    ws.onmessage = (event) => {
      if (typeof event.data === "string") term.write(event.data);
    };
    ws.onclose = () => {
      takeRef.current(); // a socket that never opened: drop the login
      closedRef.current();
    };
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

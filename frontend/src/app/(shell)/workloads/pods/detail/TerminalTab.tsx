"use client";

import { useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { buildStreamURL } from "@/lib/api/wsUrl";
import { closedHint } from "@/lib/closedReason";
import { t } from "@/lib/i18n/translate";
import { isLeaveShortcut, isPasteShortcut } from "@/lib/terminalKeys";
import { terminalThemes, useResolvedTheme } from "@/lib/theme";
import type { ContainerSummary } from "@/lib/types";

type Status = "connecting" | "connected" | "disconnected";

// A real shell into the pod (kubectl exec -it ... -- /bin/sh equivalent),
// not a scripted demo. See internal/stream.ServeExec on the backend for the
// WebSocket <-> remotecommand bridge this connects to.
export function TerminalTab({
  namespace,
  name,
  containers,
}: {
  namespace: string;
  name: string;
  containers: ContainerSummary[];
}) {
  const [container, setContainer] = useState(containers[0]?.name ?? "");
  const [status, setStatus] = useState<Status>("connecting");
  const containerRef = useRef<HTMLDivElement>(null);
  const headerRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  const theme = useResolvedTheme();

  // a change of theme recolours the open terminal without reconnecting it
  useEffect(() => {
    if (termRef.current) termRef.current.options.theme = terminalThemes[theme];
  }, [theme]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    setStatus("connecting");

    const term = new Terminal({
      convertEol: true,
      fontFamily: "var(--font-mono), ui-monospace, monospace",
      fontSize: 12,
      theme:
        terminalThemes[
          document.documentElement.getAttribute("data-theme") === "light"
            ? "light"
            : "dark"
        ],
    });
    const fitAddon = new FitAddon();
    termRef.current = term;
    term.loadAddon(fitAddon);
    term.open(el);
    // false = xterm leaves the key alone, so the browser pastes (or gets the way out)
    term.attachCustomKeyEventHandler((e) => {
      if (isLeaveShortcut(e)) {
        e.preventDefault();
        if (e.type === "keydown") headerRef.current?.focus();
        return false;
      }
      return !isPasteShortcut(e);
    });
    fitAddon.fit();

    let ws: WebSocket | undefined;
    let cancelled = false;

    function sendResize() {
      if (ws?.readyState === WebSocket.OPEN) {
        ws.send(
          JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows }),
        );
      }
    }

    const dataDisposable = term.onData((data) => {
      if (ws?.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: "stdin", data }));
      }
    });

    const resizeObserver = new ResizeObserver(() => {
      fitAddon.fit();
      sendResize();
    });
    resizeObserver.observe(el);

    (async () => {
      const query = container
        ? `?container=${encodeURIComponent(container)}`
        : "";
      const wsUrl = await buildStreamURL(
        `/api/v1/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/exec${query}`,
      );
      if (cancelled) return;
      ws = new WebSocket(wsUrl);

      ws.onopen = () => {
        setStatus("connected");
        sendResize();
      };
      ws.onclose = () => setStatus("disconnected");
      ws.onerror = () => setStatus("disconnected");
      ws.onmessage = (event) => {
        if (typeof event.data !== "string") return;
        term.write(event.data);
        const hint = closedHint(event.data, t);
        if (hint) term.write(`${hint}\r\n`);
      };
    })();

    return () => {
      cancelled = true;
      dataDisposable.dispose();
      resizeObserver.disconnect();
      ws?.close();
      termRef.current = null;
      term.dispose();
    };
  }, [namespace, name, container]);

  return (
    <div className="flex flex-col gap-2.5">
      <div
        ref={headerRef}
        tabIndex={-1}
        className="flex items-center gap-2 font-mono text-xs text-text-faint"
      >
        <span>Container:</span>
        {containers.length > 1 ? (
          <select
            value={container}
            onChange={(e) => setContainer(e.target.value)}
            className="rounded-md border border-border bg-surface px-1.5 py-0.5 text-text"
          >
            {containers.map((c) => (
              <option key={c.name} value={c.name}>
                {c.name}
              </option>
            ))}
          </select>
        ) : (
          <span className="text-text">{container || "—"}</span>
        )}
        <span>· {status}</span>
      </div>
      <div
        ref={containerRef}
        className="h-[440px] rounded-[10px] border border-border bg-code-bg p-2"
      />
      <div className="text-[11px] text-text-faint">
        Press Ctrl+M to leave the terminal.
      </div>
    </div>
  );
}

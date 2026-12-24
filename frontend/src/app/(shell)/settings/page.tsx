"use client";

import { useRememberedState } from "@/lib/hooks/useRememberedState";
import Link from "next/link";
import { useState } from "react";
import { useCRDs } from "@/lib/hooks/useCRDs";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { PuzzleIcon } from "@/components/icons";
import { KeycloakSetup } from "./KeycloakSetup";
import {
  SettingsTabs,
  type SettingsTab,
} from "@/components/settings/SettingsTabs";
import {
  AboutHelp,
  OverviewHelp,
  RolesHelp,
  StartHelp,
  TroubleshootingHelp,
} from "./HelpGuides";
import { ClusterHelp } from "./help/ClusterHelp";
import { NodeHelp } from "./help/NodeHelp";
import { MarketplaceHelp } from "./help/MarketplaceHelp";
import { GitOpsHelp } from "./help/GitOpsHelp";
import { CustomResourcesHelp } from "./help/CustomResourcesHelp";
import { KeycloakHelp } from "./help/KeycloakHelp";
import { ObservabilityHelp } from "./help/ObservabilityHelp";

type HelpSection =
  | "overview"
  | "start"
  | "roles"
  | "cluster"
  | "node"
  | "marketplace"
  | "gitops"
  | "crds"
  | "keycloak"
  | "observability"
  | "troubleshooting"
  | "about";

const helpSections: { id: HelpSection; label: string; group?: string }[] = [
  { id: "overview", label: "Что умеет Vinaire", group: "Начало" },
  { id: "start", label: "С чего начать" },
  { id: "roles", label: "Права и роли" },
  { id: "cluster", label: "Подключение кластера", group: "Инструкции" },
  { id: "node", label: "Добавление ноды" },
  { id: "marketplace", label: "Marketplace (Helm)" },
  { id: "gitops", label: "GitOps" },
  { id: "crds", label: "Кастомные ресурсы" },
  { id: "keycloak", label: "Вход по логину и паролю" },
  { id: "observability", label: "Метрики, логи, алерты" },
  { id: "troubleshooting", label: "Частые проблемы", group: "Справочное" },
  { id: "about", label: "О проекте и лицензия" },
];

// Cluster management via the web UI: adding a cluster here persists it (a
// Secret in this backend's own namespace — see AGENTS.md's core rule) so
// it survives a pod restart, and registers it live immediately, no
// redeploy needed. Only available when Vinaire itself runs in-cluster —
// the backend reports that explicitly via a 503 if not, surfaced below the
// same way any other "unavailable" state is in this app.
export default function SettingsPage() {
  const [tab, setTab] = useRememberedState<SettingsTab>("settings-tab", "help");
  const [helpSection, setHelpSection] = useState<HelpSection>("overview");
  const { data: crds, error: crdsError, isLoading: crdsLoading } = useCRDs();

  return (
    <div className="flex flex-col gap-[18px] px-8 py-7">
      <SettingsTabs active={tab} onTab={setTab} />

      {tab === "crds" && (
        <div className="max-w-2xl rounded-[10px] border border-border bg-surface p-5">
          <div className="mb-1 text-[13px] font-semibold">Custom Resources</div>
          <div className="mb-4 text-xs text-text-muted">
            Every CRD installed on the connected cluster — see the
            &ldquo;Справка&rdquo; tab for what these are and why they show up
            here.
          </div>

          {crdsError ? (
            <div className="text-sm text-err">
              Failed to load Custom Resources: {friendlyErrorMessage(crdsError)}
            </div>
          ) : crdsLoading || !crds ? (
            <div className="text-sm text-text-muted">Loading…</div>
          ) : crds.length === 0 ? (
            <div className="text-sm text-text-muted">
              No CRDs installed on this cluster.
            </div>
          ) : (
            <div className="flex flex-col gap-1.5">
              {crds.map((crd) => (
                <Link
                  key={crd.name}
                  href={`/custom-resources?crd=${encodeURIComponent(crd.name)}`}
                  className="flex items-center justify-between rounded-md border border-border bg-surface-2 px-3 py-2"
                >
                  <span className="flex items-center gap-2 text-[12.5px]">
                    <PuzzleIcon />
                    {crd.kind}
                  </span>
                  <span className="font-mono text-[11px] text-text-faint">
                    {crd.group}/{crd.version}
                  </span>
                </Link>
              ))}
            </div>
          )}
        </div>
      )}

      {tab === "signin" && <KeycloakSetup />}

      {tab === "help" && (
        <div className="flex gap-6">
          <nav
            aria-label="Разделы справки"
            className="sticky top-0 flex max-h-[calc(100vh-12rem)] w-56 shrink-0 flex-col gap-1 self-start overflow-auto"
          >
            {helpSections.map((s) => (
              <div key={s.id} className="flex flex-col gap-1">
                {s.group && (
                  <div className="mt-3 px-3 pb-0.5 text-[10.5px] uppercase tracking-wider text-text-faint first:mt-0">
                    {s.group}
                  </div>
                )}
                <button
                  type="button"
                  onClick={() => setHelpSection(s.id)}
                  className={`rounded-md px-3 py-2 text-left text-[13px] ${
                    helpSection === s.id
                      ? "bg-surface-2 font-semibold text-accent-text"
                      : "text-text-muted hover:bg-surface-2"
                  }`}
                >
                  {s.label}
                </button>
              </div>
            ))}
          </nav>

          <div className="help-prose min-w-0 max-w-5xl flex-1 rounded-[10px] border border-border bg-surface p-7 text-[14px] leading-relaxed">
            {helpSection === "overview" && <OverviewHelp />}
            {helpSection === "start" && <StartHelp />}
            {helpSection === "roles" && <RolesHelp />}
            {helpSection === "cluster" && <ClusterHelp />}
            {helpSection === "node" && <NodeHelp />}
            {helpSection === "marketplace" && <MarketplaceHelp />}
            {helpSection === "gitops" && <GitOpsHelp />}
            {helpSection === "crds" && <CustomResourcesHelp />}
            {helpSection === "keycloak" && <KeycloakHelp />}
            {helpSection === "observability" && <ObservabilityHelp />}
            {helpSection === "troubleshooting" && <TroubleshootingHelp />}
            {helpSection === "about" && <AboutHelp />}
          </div>
        </div>
      )}
    </div>
  );
}

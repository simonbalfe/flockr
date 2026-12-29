/// <reference types="vite/client" />
import type { ComponentType } from "react";

export interface ProviderActionsProps {
  connected: boolean;
  onFlash: (msg: string) => void;
}

export interface IntegrationExtras {
  providerActions?: Record<string, ComponentType<ProviderActionsProps>>;
  authTypes?: { value: string; label: string }[];
}

const modules = Object.values(
  import.meta.glob<{ extras: IntegrationExtras }>("./private_*.tsx", { eager: true }),
);

export const providerActions: Record<string, ComponentType<ProviderActionsProps> | undefined> = Object.assign(
  {},
  ...modules.map((module) => module.extras.providerActions),
);

export const extraAuthTypes = modules.flatMap((module) => module.extras.authTypes ?? []);

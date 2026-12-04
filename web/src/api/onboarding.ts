// The first-run wizard's API (app/product/onboarding.go): whether a model provider is usable, connecting one, and the
// demo project whose workflow runs with no API key. A server without these routes (404/501) answers null: the wizard
// then cannot tell the provider state and skips that step.
import { useQuery } from "@tanstack/react-query";
import { api, isUnsupported } from "./client";
import type { ProjectWithRole, Workflow, WorkflowRun } from "./types";

export interface ProviderSnapshot {
  name: string;
  baseUrl?: string;
  /** a key is stored for it already */
  hasKey?: boolean;
  /** where a key that is not stored comes from ("env OPENAI_API_KEY") */
  keyFrom?: string;
  /** it needs no key (an endpoint on the server's machine) */
  noKey?: boolean;
}

export interface ModelStatus {
  configured: boolean;
  provider?: string;
  model?: string;
  keySource?: string;
  providers: ProviderSnapshot[];
}

export interface OnboardingStatus {
  /** null: the server cannot tell */
  model: ModelStatus | null;
  canConfigure: boolean;
  demo: boolean;
  demoRunnable: boolean;
  demoProjectId?: string;
}

export interface ConnectResult {
  provider: string;
  model?: string;
  restartNeeded: boolean;
  hint?: string;
}

export interface DemoResult {
  project: ProjectWithRole;
  workflow: Workflow;
  created: boolean;
  run?: WorkflowRun;
  reason?: string;
}

export const onboardingKey = ["onboarding"] as const;

/** The wizard's status, or null when the server has no onboarding routes. */
export const useOnboardingStatus = (enabled = true) =>
  useQuery({
    queryKey: onboardingKey,
    queryFn: async () => {
      try {
        return await api.get<OnboardingStatus>("/onboarding");
      } catch (e) {
        if (isUnsupported(e)) return null;
        throw e;
      }
    },
    enabled,
    retry: false,
    staleTime: 30_000,
  });

export const listProviderModels = (provider: string, apiKey: string) => api.post<{ models: string[] }>("/onboarding/provider/models", { provider, apiKey });
export const connectProvider = (provider: string, apiKey: string, model: string) => api.post<ConnectResult>("/onboarding/provider", { provider, apiKey, model });
export const seedDemo = (start: boolean) => api.post<DemoResult>("/onboarding/demo", { start });

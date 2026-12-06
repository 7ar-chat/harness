// Personal access tokens: what an MCP client (Claude Desktop, Claude Code, Cursor) authenticates with at /mcp.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "./client";
import { toastError } from "./queries";
import type { AccessTokenList, CreatedAccessToken } from "./types";

export const tokensKey = ["me", "tokens"] as const;

export const useAccessTokens = () => useQuery({ queryKey: tokensKey, queryFn: () => api.get<AccessTokenList>("/me/tokens"), retry: false });

/** The body of POST /me/tokens (an unnamed struct on the server). expiresInDays 0 or absent: the token does not expire. */
export interface NewAccessToken {
  name: string;
  expiresInDays?: number;
}

export function useCreateAccessToken() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: NewAccessToken) => api.post<CreatedAccessToken>("/me/tokens", v),
    onSuccess: () => void qc.invalidateQueries({ queryKey: tokensKey }),
    onError: toastError,
  });
}

export function useRevokeAccessToken() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => api.del(`/me/tokens/${encodeURIComponent(id)}`),
    onSuccess: () => void qc.invalidateQueries({ queryKey: tokensKey }),
    onError: toastError,
  });
}

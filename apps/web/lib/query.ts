"use client";

import { QueryClient } from "@tanstack/react-query";

// One client per tab. Failed requests are shown at once with a retry button rather than
// retried silently, and nothing refetches behind a reviewer's back on window focus.
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: { retry: false, refetchOnWindowFocus: false, staleTime: 0 },
    mutations: { retry: false },
  },
});

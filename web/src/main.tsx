import { lazy, StrictMode, Suspense } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import "./styles.css";

const FlockrApp = lazy(() => import("./components/FlockrApp").then(m => ({ default: m.FlockrApp })));

document.documentElement.classList.remove("dark");

const preloadReloadKey = "flockr:vite-preload-reloaded";
window.addEventListener("vite:preloadError", (event) => {
  event.preventDefault();
  try {
    if (sessionStorage.getItem(preloadReloadKey) === "1") {
      return;
    }
    sessionStorage.setItem(preloadReloadKey, "1");
  } catch {}
  window.location.reload();
});
window.setTimeout(() => {
  try {
    sessionStorage.removeItem(preloadReloadKey);
  } catch {}
}, 10_000);

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 60_000,
      gcTime: 10 * 60_000,
      refetchOnWindowFocus: false,
    },
  },
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <Suspense fallback={null}>
        <FlockrApp />
      </Suspense>
    </QueryClientProvider>
  </StrictMode>
);

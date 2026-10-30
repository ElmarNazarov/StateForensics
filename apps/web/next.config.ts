import type { NextConfig } from "next";

// Static export: the Go API serves `out/` (SF_WEB_DIR) on the same origin, so the bundle
// carries no API URL and no credentials.
const config: NextConfig = {
  output: "export",
  images: { unoptimized: true },
  poweredByHeader: false,
  reactStrictMode: true,
};
export default config;

import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The build lands in internal/webui/dist, which the Go binary embeds.
// `npm run dev` proxies the API to a local `stewardd serve`.
export default defineConfig({
  plugins: [react()],
  build: { outDir: "../internal/webui/dist", emptyOutDir: true, sourcemap: false },
  server: { proxy: { "/v1": "http://127.0.0.1:7474" } },
});

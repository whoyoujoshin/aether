import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5174,
    proxy: {
      "/api": "http://127.0.0.1:8408",
      "/g": "http://127.0.0.1:8408",
      "/healthz": "http://127.0.0.1:8408",
      "/metrics": "http://127.0.0.1:8408",
      "/openapi.json": "http://127.0.0.1:8408",
      "/mcp": "http://127.0.0.1:8408",
      "/discovery": "http://127.0.0.1:8408",
    },
  },
});

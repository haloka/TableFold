import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import wails from "@wailsio/runtime/plugins/vite";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const hasWailsEventBindings =
  fs.existsSync(path.join(__dirname, "bindings/github.com/wailsapp/wails/v3/internal/eventcreate.ts")) ||
  fs.existsSync(path.join(__dirname, "bindings/github.com/wailsapp/wails/v3/internal/eventcreate.js"));

// https://vitejs.dev/config/
export default defineConfig({
  server: {
    host: "127.0.0.1",
    port: Number(process.env.WAILS_VITE_PORT) || 9245,
    strictPort: true,
    proxy: {
      "/api": "http://127.0.0.1:8080",
    },
  },
  build: {
    chunkSizeWarningLimit: 600,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "codemirror", test: /node_modules[\\/](@codemirror|@lezer|codemirror)/ },
            { name: "sql-formatter", test: /node_modules[\\/]sql-formatter/ },
            { name: "react-vendor", test: /node_modules[\\/](react|react-dom|@tanstack)/ },
          ],
        },
      },
    },
  },
  plugins: [react(), ...(hasWailsEventBindings ? [wails("./bindings")] : [])],
});

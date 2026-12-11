import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The bundle is served from the node itself, so assets resolve from the root.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
});

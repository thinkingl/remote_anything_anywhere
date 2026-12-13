import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// The console is tested in a DOM: the failures that matter here are the ones
// that only appear when a component renders against real API shapes.
export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.tsx"],
  },
});

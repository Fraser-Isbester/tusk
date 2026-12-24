import { site } from "labs/theme";
import { defineConfig } from "astro/config";

export default defineConfig(
  site("tusk", {
    sidebar: [
      { label: "Use it", items: ["start", "interface", "connect", "rules", "daemon", "notifications"] },
      { label: "Understand it", items: ["views", "safety", "explain", "audit"] },
      { label: "Look it up", items: ["config", "rule-reference", "metrics", "cli", "tuskd"] },
    ],
  }),
);

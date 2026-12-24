import { site } from "labs/theme";
import { defineConfig } from "astro/config";

export default defineConfig(
  site("tusk", {
    sidebar: [
      { label: "Guides", items: ["start", "interface", "connect", "rules", "daemon", "notifications"] },
      { label: "Concepts", items: ["views", "safety", "explain", "audit"] },
      { label: "Reference", items: ["config", "rule-reference", "metrics", "cli", "tuskd"] },
    ],
  }),
);

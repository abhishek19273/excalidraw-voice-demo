import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

export default defineConfig({
  plugins: [react()],
  // Excalidraw's prebuilt bundle reads this at module scope.
  define: { "process.env.IS_PREACT": JSON.stringify("false") },
  // `npm run dev` beside `npm run gateway`: the page on 5173, the functions on 8788.
  server: { proxy: { "/api": "http://127.0.0.1:8788" } },
});

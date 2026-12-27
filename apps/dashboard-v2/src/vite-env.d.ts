/// <reference types="vite/client" />

// Removed by Vite from every production build. Native feature gating owns startup.
declare const __BROWSER_SPIKE_PROBE__: boolean;

// Injected by vite.config.ts from tauri.conf.json and git; empty strings when unavailable.
declare const __APP_BUILD__: { version: string; commit: string; date: string; mode: string };

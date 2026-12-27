# Amadeus desktop app

Tauri 2, React 19 and Tailwind 4. The interface is in `src`, the native side in `src-tauri`.

```sh
npm ci
npm run dev          # the interface alone, in a browser
npm test             # vitest and node tests
npx tsc --noEmit
```

Colours and sizes come from `src/index.css`; the phone app copies its colours from there, and a test in `apps/mobile` checks that they match.

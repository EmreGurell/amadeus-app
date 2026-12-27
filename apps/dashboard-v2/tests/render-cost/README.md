# Render cost of a long chat

Draws a synthetic chat (2,500 items by default) with the app's real transcript, loading state and composer frame, in a WKWebView of its own, and prints the CPU share of that view's WebContent and GPU processes. It does not touch the installed app, the gateway or the backend, and it is not part of `npm test` (macOS only).

```sh
# from apps/dashboard-v2
npx vite build --config tests/render-cost/vite.config.ts --outDir /tmp/render-cost/page
swiftc -O tests/render-cost/measure.swift -o /tmp/render-cost/measure
/tmp/render-cost/measure /tmp/render-cost/page "items=2500&running=1" 12
```

- `running=0` is a finished chat; it should sit at 0%.
- `avatar=custom` gives the agent its own animated avatar; `off=avatarCheap` puts the library's unchanged writes back; `away=1` scrolls the running turn out of view.
- `PROBE=<file.js>` runs a script in the page after the measurement and prints what it returns (`grow(items)` appends to the chat).
- CPU shares move a lot between runs (machine load, core type): compare variants by alternating them several times.
- `off=beam,label,cells,spin,pulse` switches animations off, to find out which one costs what. `svgClip`, `svgTransform` and `relative` try out cheaper layouts; `noSkip` draws the off-screen turns the app skips (see `main.tsx`).
- The window is placed outside every screen and never takes focus; the tool exits if it would be visible.
- A fourth argument is a path for a `sample` of the page's process. `SETTLE=12` sets the seconds before the clock starts.

The rules the numbers led to are kept by `tests/infinite-animations.test.ts`.

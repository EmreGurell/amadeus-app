# Contributing

Bug reports, usability feedback and pull requests are welcome. For a large change, open an issue first and describe what the person using the app should see. Remove private code, account details and local paths from anything you post.

## Set up

You need Go (the version in `go.mod`), Node.js 24, Rust with [rustup](https://rustup.rs/), and on macOS Xcode's command line tools. The phone app's tests need Node.js 26.

```sh
(cd apps/dashboard/backend && npm ci && npm run build)
(cd apps/dashboard-v2 && npm ci)
```

Two ways to run it:

- **As people get it** (own data folders and ports): prepare the services with `node scripts/release/build-runtime.mjs`, then in `apps/dashboard-v2` run
  `npx tauri build --bundles app --features standalone --config src-tauri/tauri.release.conf.json --config '{"bundle":{"createUpdaterArtifacts":false}}'`.
- **From the checkout** (macOS): the app starts the scripts in `deploy/local`, which expect the gateway at `~/.local/bin/amadeus-gateway` (`go build -o ~/.local/bin/amadeus-gateway ./apps/gateway/cmd/gateway`) and its token in the Keychain. Then `npx tauri dev` in `apps/dashboard-v2`.

GitHub sign-in needs an OAuth app of your own (`GITHUB_OAUTH_CLIENT_ID`, `GITHUB_OAUTH_CLIENT_SECRET`); without one it is off.

## Check your change

```sh
go vet ./... && go test ./...
(cd apps/dashboard/backend && npx tsc --noEmit && npm test)
(cd apps/dashboard-v2 && npx tsc --noEmit && npx vitest run && node --test tests/*.test.mjs)
(cd apps/dashboard-v2/src-tauri && cargo test)
(cd apps/mobile && npm ci && npx tsc --noEmit && npm test)
```

The interface is written in Turkish and translated: a new text goes through `t("…")` with its English in `apps/dashboard-v2/src/locales/en-app.ts`. Say in the pull request what you could not test, and add a screenshot for a visible change. If you bring in someone else's material, add its licence to `THIRD_PARTY_NOTICES.md`.

Making a release: [scripts/release/README.md](scripts/release/README.md).

<p align="center"><img src="apps/dashboard-v2/src-tauri/icons/128x128@2x.png" width="96" alt=""></p>
<h1 align="center">Amadeus</h1>
<p align="center">A desktop app for working with AI agents on your own computer.</p>
<p align="center"><a href="../../releases">Download</a> · <a href="CONTRIBUTING.md">Build from source</a> · <a href="../../issues/new">Give feedback</a> · <a href="LICENSE">MIT</a></p>

Chats, bots, automations and notes live in one window, and the work runs through your own Claude, Codex, Antigravity, OpenRouter or local Ollama accounts. There is no Amadeus account: nothing to sign up for. The interface is in Turkish and English.

- **Chats** with files, plans, permission cards and helper bots that work in parallel
- **Bots** with their own character, model, permissions and connections, alone or several in one group
- **Automations** that run on a schedule and write their result to a chat
- **Notes** from a Markdown folder, for example an Obsidian vault
- **Permission control**: every bot asks first, unless you say otherwise; on macOS commands can run inside a sandbox

## Install

Take the file for your computer from [Releases](../../releases).

| System | File |
|---|---|
| macOS 13.5 or newer, Apple chip | `Amadeus_…_aarch64.dmg` |
| macOS 13.5 or newer, Intel (not tested) | `Amadeus_…_x64.dmg` |
| Windows 10 or 11, x64 (experimental, not tested on real machines yet) | `Amadeus_…_x64-setup.exe` |

Betas are not notarized by Apple and the Windows installer is not signed, so the system warns or blocks at the first start. On macOS, allow it under **System Settings → Privacy & Security**.

**Updates.** The app looks for new versions by itself and installs one when you say so. Choose Stable or Beta under **Settings → General**. An update is installed only if it carries this project's signature.

**First steps.** Install and sign in to at least one provider (for example the Claude or Codex command line tool), check it under **Settings → Providers**, and start a chat in a folder you trust.

Your chats, bots and notes are kept on your computer. What you send to a bot goes to the provider you chose, under that provider's terms, and uses your quota.

## Parts

| Folder | What it is |
|---|---|
| `apps/dashboard-v2` | Desktop app (Tauri, React) |
| `apps/dashboard/backend` | Data service (NestJS, SQLite) |
| `apps/gateway`, `cmd`, `internal` | Gateway that runs the agents (Go) |
| `apps/mobile` | Phone app (Expo); needs a server you run yourself |
| `packages/chat-core` | Chat logic shared by desktop and phone |
| `deploy/docker` | Running it on your own server |

## License

[MIT](LICENSE). Third-party material: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [the desktop app's notices](apps/dashboard-v2/THIRD_PARTY_NOTICES.md).

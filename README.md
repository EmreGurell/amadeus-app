<p align="center"><img src="apps/dashboard-v2/src-tauri/icons/128x128@2x.png" width="96" alt=""></p>
<h1 align="center">Amadeus</h1>
<p align="center">A desktop app for working with AI agents on your own computer.</p>
<p align="center">
  <a href="../../releases">Download</a> ·
  <a href="#install">Install</a> ·
  <a href="#first-steps">First steps</a> ·
  <a href="CONTRIBUTING.md">Build from source</a> ·
  <a href="../../issues/new">Give feedback</a>
</p>

![A chat in Amadeus: a bot fixed a slow page while two helper bots keep working](assets/readme/chat.png)

Amadeus puts chats, bots, automations and notes in one window. The work runs through accounts you already have: Claude, Codex, OpenRouter or models on your own computer with Ollama. Google's Antigravity can be added too, but has not been tried with a real account yet.

There is no Amadeus account to create. The interface is in English and Turkish.

> **Amadeus is in beta.** It is used daily on a Mac with an Apple chip. Expect rough edges, and keep a copy of anything important.

## What you can do

- **Chat in a folder.** The bot reads, edits and runs things there. You see each step, the changed lines and the cost.
- **Stay in control.** Bots ask before they act unless you choose otherwise. On macOS, commands can also run inside a sandbox.
- **Make your own bots.** Give each one a character, a model, permissions and skills.
- **Let them work together.** A bot can call helper bots that work at the same time, or you can put several in one group.
- **Set up automations.** Describe a job and when it should run; the result is written to a chat.
- **Use your notes.** Open a folder of Markdown files, such as an Obsidian vault, and let bots search it.
- **Add skills and connections** from the store, from GitHub or by hand.

<details>
<summary><b>Bots</b></summary>

![The bots page with four bots, each with its own character and job](assets/readme/bots.png)

</details>

<details>
<summary><b>Automations</b></summary>

![The automations page with a list of scheduled jobs and their last runs](assets/readme/automations.png)

</details>

<details>
<summary><b>Notes</b></summary>

![The notes page with a folder on the left and an open note on the right](assets/readme/notes.png)

</details>

The pictures show made-up sample data.

## Install

Take the file for your computer from [Releases](../../releases).

| System | File | State |
|---|---|---|
| macOS 13.5 or newer, Apple chip | `Amadeus_…_aarch64.dmg` | Beta |
| macOS 13.5 or newer, Intel | `Amadeus_…_x64.dmg` | Not tested |
| Windows 10 or 11, x64 | `Amadeus_…_x64-setup.exe` | Experimental, not tested on a real computer |
| Linux | none yet | |

**The first start shows a warning.** Betas are not checked by Apple, and the Windows installer is not signed.

- **macOS:** open the app once and close the warning. Then go to **System Settings → Privacy & Security** and choose **Open Anyway**.
- **Windows:** if SmartScreen stops the installer, choose **More info → Run anyway**.

**Updates** come from inside the app. When it starts, a small window looks for a new version, installs it and opens the app; **Not now** leaves that version out. If one comes out while the app is open, a button at the bottom left installs it. Choose Stable or Beta under **Settings → General**. Only an update that carries this project's signature is installed.

## First steps

1. Install the command line tool of a provider you use, for example [Claude Code](https://code.claude.com/docs/en/overview) or [Codex](https://github.com/openai/codex), and sign in. For local models, install [Ollama](https://ollama.com).
2. Open Amadeus and check the provider under **Settings → Providers**.
3. Start a new chat, choose a folder you trust and write what you need.

## Your data

Chats, bots and notes are kept on your computer. What you send to a bot goes to the provider you chose, under that provider's terms, and uses your quota there. With Ollama, a model that runs locally keeps the conversation on your computer.

Found a security problem? Please report it [privately](SECURITY.md).

## Find your way around the code

| Folder | What it is |
|---|---|
| `apps/dashboard-v2` | Desktop app (Tauri, React) |
| `apps/dashboard/backend` | Data service (NestJS, SQLite) |
| `apps/gateway`, `cmd`, `internal` | Gateway that runs the agents (Go) |
| `apps/mobile` | Phone app (Expo); needs a server you run yourself |
| `packages/chat-core` | Chat logic shared by desktop and phone |
| `deploy/docker` | Running it on your own server |

To build it or send a change, start with [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE). Third-party material: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [the desktop app's notices](apps/dashboard-v2/THIRD_PARTY_NOTICES.md).

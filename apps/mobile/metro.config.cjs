const { getDefaultConfig } = require("expo/metro-config");
const path = require("node:path");

const config = getDefaultConfig(__dirname);

// Shared source lives outside the app root; keep the default watch folders.
config.watchFolders = [...(config.watchFolders ?? []), path.resolve(__dirname, "../../packages/chat-core")];

module.exports = config;

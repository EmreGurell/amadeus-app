import { BadRequestException } from '@nestjs/common';
import { CHAT_PROJECT_COLORS, CHAT_PROJECT_ICONS, type ChatProjectRow, type ProjectRow } from '../db/schema';

export interface ProjectRecipe {
  version: 1;
  name: string;
  default_branch?: string;
  github_url?: string;
  chat?: { name: string; icon: string; color: string; instructions?: string };
}

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}
function cleanName(value: unknown): value is string {
  return typeof value === 'string' && !!value.trim() && Array.from(value).length <= 80 && !/^(?:\/|[A-Za-z]:[\\/]|\\\\)/.test(value);
}
function validateUrl(value: unknown): string {
  if (typeof value !== 'string' || value !== value.trim()) throw new BadRequestException('Geçersiz repository URL');
  let url: URL;
  try { url = new URL(value); } catch { throw new BadRequestException('Geçersiz repository URL'); }
  if (url.protocol !== 'https:' || url.username || url.password || url.search || url.hash || !url.hostname || url.pathname === '/') {
    throw new BadRequestException('Repository URL HTTPS olmalı; kimlik bilgisi, sorgu ve fragment içeremez');
  }
  return value;
}

export function validateRecipe(value: unknown): ProjectRecipe {
  if (!record(value) || Object.keys(value).some((key) => !['version', 'name', 'default_branch', 'github_url', 'chat'].includes(key))) {
    throw new BadRequestException('Geçersiz proje tarifi alanları');
  }
  if (value.version !== 1 || !cleanName(value.name)) throw new BadRequestException('Geçersiz proje tarifi sürümü veya adı');
  const result: ProjectRecipe = { version: 1, name: value.name };
  if (value.default_branch !== undefined) {
    if (typeof value.default_branch !== 'string' || !value.default_branch.trim() || value.default_branch.length > 255 || /[\x00-\x20\x7f~^:?*\[\\]/.test(value.default_branch) || value.default_branch.startsWith('/') || value.default_branch.endsWith('/') || value.default_branch.includes('..') || value.default_branch.includes('//') || value.default_branch.includes('@{') || value.default_branch.endsWith('.')) {
      throw new BadRequestException('Geçersiz varsayılan branch');
    }
    result.default_branch = value.default_branch;
  }
  if (value.github_url !== undefined) result.github_url = validateUrl(value.github_url);
  if (value.chat !== undefined) {
    const chat = value.chat;
    if (!record(chat) || Object.keys(chat).some((key) => !['name', 'icon', 'color', 'instructions'].includes(key)) || !cleanName(chat.name) || typeof chat.icon !== 'string' || !(CHAT_PROJECT_ICONS as readonly string[]).includes(chat.icon) || typeof chat.color !== 'string' || !(CHAT_PROJECT_COLORS as readonly string[]).includes(chat.color) || (chat.instructions !== undefined && (typeof chat.instructions !== 'string' || Array.from(chat.instructions).length > 8000))) {
      throw new BadRequestException('Geçersiz sohbet projesi tarifi');
    }
    result.chat = { name: chat.name, icon: chat.icon, color: chat.color, ...(chat.instructions !== undefined ? { instructions: chat.instructions as string } : {}) };
  }
  return result;
}

export function exportRecipe(project: ProjectRow, chat: ChatProjectRow | undefined, includeUrl: boolean, includeInstructions: boolean): ProjectRecipe {
  return validateRecipe({
    version: 1,
    name: project.name,
    ...(project.default_branch ? { default_branch: project.default_branch } : {}),
    ...(includeUrl && project.github_url ? { github_url: project.github_url } : {}),
    ...(chat ? { chat: { name: chat.name, icon: chat.icon, color: chat.color, ...(includeInstructions ? { instructions: chat.instructions } : {}) } } : {}),
  });
}

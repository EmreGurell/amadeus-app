import { BadRequestException } from '@nestjs/common';
import {
  EMAIL_RECEIVED_EVENT,
  EMAIL_UNREAD_STATUS,
  type EmailEventFilters,
} from './rule-schedule';
import { parseUnreadSnapshot } from './rule-status';
import { assertNonEmpty } from './rule-validation';

export interface IncomingEvent {
  name: string;
  sourceSkillId?: string;
  payload: unknown;
}

export interface EmailEventPayload {
  sender: string;
  subject: string;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function normalize(value: string): string {
  return value.trim().toLowerCase();
}

function parseSourceSkillId(value: unknown): string | undefined {
  if (value === undefined) return undefined;
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException('source_skill_id boş olamaz');
  }
  return value.trim();
}

function parseEmailSender(value: unknown): string {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException('e-posta payload sender boş olamaz');
  }
  return value.trim();
}

function parseEmailPayload(payload: unknown): EmailEventPayload {
  if (!isRecord(payload)) {
    throw new BadRequestException('payload JSON nesnesi olmalı');
  }
  if (typeof payload.subject !== 'string') {
    throw new BadRequestException('e-posta payload subject metni taşımalı');
  }
  return {
    sender: parseEmailSender(payload.sender),
    subject: payload.subject,
  };
}

function parseLegacyPayload(payload: unknown): unknown {
  if (payload === undefined) return {};
  if (!isRecord(payload)) {
    throw new BadRequestException('payload JSON nesnesi olmalı');
  }
  return payload;
}

export function parseIncomingEvent(input: unknown): IncomingEvent {
  if (!isRecord(input)) {
    throw new BadRequestException('JSON nesnesi gerekli');
  }
  assertNonEmpty(input.name, 'name');
  const name = input.name.trim();
  const sourceSkillId = parseSourceSkillId(input.source_skill_id);
  if (name === EMAIL_UNREAD_STATUS) {
    if (!sourceSkillId) {
      throw new BadRequestException('email.unread source_skill_id gerektirir');
    }
    return {
      name,
      sourceSkillId,
      payload: parseUnreadSnapshot(input.payload),
    };
  }
  if (!sourceSkillId) {
    return { name, payload: parseLegacyPayload(input.payload) };
  }
  if (name !== EMAIL_RECEIVED_EVENT) {
    throw new BadRequestException('desteklenmeyen kaynak olayı');
  }
  return {
    name,
    sourceSkillId,
    payload: parseEmailPayload(input.payload),
  };
}

function emailFiltersMatch(
  filters: unknown,
  payload: unknown,
): boolean {
  if (filters === undefined) return isEmailPayload(payload);
  if (!isRecord(filters) || !isEmailPayload(payload)) return false;
  const keys = Object.keys(filters);
  if (keys.some((key) => key !== 'sender' && key !== 'subject_contains')) {
    return false;
  }
  const typed = filters as EmailEventFilters;
  if (
    typed.sender &&
    normalize(typed.sender) !== normalize(payload.sender)
  ) {
    return false;
  }
  if (
    typed.subject_contains &&
    !normalize(payload.subject).includes(normalize(typed.subject_contains))
  ) {
    return false;
  }
  return true;
}

function isEmailPayload(value: unknown): value is EmailEventPayload {
  return (
    isRecord(value) &&
    typeof value.sender === 'string' &&
    value.sender.trim().length > 0 &&
    typeof value.subject === 'string'
  );
}

export function eventTriggerMatches(
  config: unknown,
  incoming: IncomingEvent,
): boolean {
  if (!isRecord(config) || config.type !== 'event') return false;
  if (typeof config.name !== 'string' || config.name !== incoming.name) {
    return false;
  }
  const sourced =
    typeof config.source_skill_id === 'string' &&
    config.source_skill_id.length > 0;
  if (!incoming.sourceSkillId) return !sourced;
  if (!sourced || config.source_skill_id !== incoming.sourceSkillId) {
    return false;
  }
  return emailFiltersMatch(config.filters, incoming.payload);
}

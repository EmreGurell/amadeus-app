import {
  BadRequestException,
  Inject,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { and, eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import {
  agentSkills,
  agents,
  projects,
  skills,
  type RoutineDeliveryTarget,
  type RoutineSource,
} from '../db/schema';
import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';
import {
  isSourcedEventTrigger,
  isStatusTrigger,
  type ScheduleTriggerConfig,
  type TriggerConfig,
} from './rule-schedule';
import { parseTriggerConfig } from './rule-validation';

const MAX_DRAFT_TEXT_CHARS = 10_000;
const AI_ROUTE_TIMEOUT_MS = 120_000;
const FALLBACK_SCHEDULE: ScheduleTriggerConfig = { type: 'daily', at: '09:00' };

export interface RuleDraft {
  name: string;
  prompt: string;
  trigger_config: TriggerConfig;
  project_id: number | null;
  sources: RoutineSource[];
  delivery_targets: RoutineDeliveryTarget[];
  warning?: string;
}

interface DraftContext {
  brand: string;
  projects: Array<{ id: number; name: string }>;
  skills: Array<{ id: string; name: string }>;
  memoryScopes: string[];
}

@Injectable()
export class RuleDraftService {
  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  async draftInput(input: unknown): Promise<RuleDraft> {
    if (typeof input !== 'object' || input === null || Array.isArray(input)) {
      throw new BadRequestException('JSON nesnesi gerekli');
    }
    const body = input as Record<string, unknown>;
    return this.draft(
      body.text as string,
      body.agent_id as string,
      this.validateTimeZone(body.time_zone),
    );
  }

  async draft(
    text: string,
    agentId: string,
    timeZone = 'UTC',
  ): Promise<RuleDraft> {
    const cleanText = this.validateText(text);
    const context = this.loadContext(agentId);
    try {
      const output = await this.requestDraft(cleanText, context, timeZone);
      return this.parseDraft(output, cleanText, context);
    } catch {
      return this.fallback(
        cleanText,
        'Taslak otomatik hazırlanamadı; alanları elle düzenleyebilirsin.',
      );
    }
  }

  private validateText(text: string): string {
    if (typeof text !== 'string')
      throw new BadRequestException('text metin olmalı');
    if (text.trim().length === 0)
      throw new BadRequestException('text boş olamaz');
    return text.trim().slice(0, MAX_DRAFT_TEXT_CHARS);
  }

  private validateTimeZone(value: unknown): string {
    if (value === undefined) return 'UTC';
    if (typeof value !== 'string' || value.length > 100) {
      throw new BadRequestException('time_zone geçersiz');
    }
    try {
      new Intl.DateTimeFormat('en-US', { timeZone: value }).format();
      return value;
    } catch {
      throw new BadRequestException('time_zone geçersiz');
    }
  }

  private loadContext(agentId: string): DraftContext {
    if (typeof agentId !== 'string' || agentId.trim().length === 0) {
      throw new BadRequestException('agent_id boş olamaz');
    }
    const agent = this.db
      .select()
      .from(agents)
      .where(eq(agents.id, agentId))
      .get();
    if (!agent || agent.disabled)
      throw new NotFoundException('Bot bulunamadı veya devre dışı');
    const memoryScopes = this.parseMemoryScopes(agent.memory_read_scopes);
    const allowedSkills = this.db
      .select({ id: skills.id, name: skills.name })
      .from(agentSkills)
      .innerJoin(skills, eq(agentSkills.skill_id, skills.id))
      .where(
        and(
          eq(agentSkills.agent_id, agentId),
          eq(skills.type, 'mcp'),
          eq(skills.active, true),
        ),
      )
      .all();
    return {
      brand: agent.brand,
      projects: this.db
        .select({ id: projects.id, name: projects.name })
        .from(projects)
        .all(),
      skills: allowedSkills,
      memoryScopes,
    };
  }

  private parseMemoryScopes(raw: string | null): string[] {
    if (!raw) return [];
    try {
      const value: unknown = JSON.parse(raw);
      return Array.isArray(value)
        ? value.filter((item): item is string => typeof item === 'string')
        : [];
    } catch {
      return [];
    }
  }

  private async requestDraft(
    text: string,
    context: DraftContext,
    timeZone: string,
  ): Promise<string> {
    const response = await fetch(`${gatewayUrl()}/v1/route`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...gatewayAuthHeaders() },
      body: JSON.stringify({
        brand: context.brand,
        prompt: this.buildPrompt(text, context, timeZone, new Date()),
      }),
      signal: AbortSignal.timeout(AI_ROUTE_TIMEOUT_MS),
    });
    if (!response.ok) throw new Error(`gateway HTTP ${response.status}`);
    const body = (await response.json()) as { output?: string };
    if (!body.output) throw new Error('gateway boş yanıt verdi');
    return body.output;
  }

  private buildPrompt(
    text: string,
    context: DraftContext,
    timeZone: string,
    referenceTime: Date,
  ): string {
    return [
      'Kullanıcının Türkçe rutin tarifini düzenlenebilir bir rutin taslağına çevir.',
      'Yalnız verilen proje/kaynak kimliklerini kullan; emin değilsen null veya boş liste seç.',
      'Zamanlama daily, weekly, interval, once, email.received olayı veya email.unread durum sorgusu olabilir.',
      'Zamanlama şekli örneği: {"type":"daily","at":"09:00"}',
      'Olay şekli örneği: {"type":"event","name":"email.received","source_skill_id":"<izinli skill id>","filters":{"sender":"...","subject_contains":"..."}}',
      'Durum şekli örneği: {"type":"status","name":"email.unread","source_skill_id":"<izinli skill id>","every_minutes":60,"remind_while_true":false,"filters":{"sender":"...","subject_contains":"..."}}',
      'filters.sender tam eşleşir, subject_contains alt dizedir; ikisi de isteğe bağlı. Bilinmeyen filtre alanı yok.',
      'remind_while_true yalnız kullanıcı açıkça tekrar hatırlatmasını istediğinde true olur; every_minutes en az 5.',
      'source_keys içinde open_work, seçili projedeki güncel açık görevlerdir.',
      'source_skill_id yalnız aşağıdaki MCP kaynaklarından biri olmalı.',
      'Haftanın günleri mon..sun; saat HH:MM, interval en az 5 dakika, once offset içeren ISO 8601 olmalı.',
      `Kullanıcının saat dilimi: ${timeZone}`,
      `Referans zaman (UTC): ${referenceTime.toISOString()}`,
      'Göreli tarihleri kullanıcının saat diliminde bu referans zamana göre çöz.',
      'ÇIKTI SADECE JSON:',
      '{"name":"...","prompt":"...","trigger_config":<zamanlama, olay veya durum şekli>,"project_id":1|null,"source_keys":["open_work","memory:projects","skill:id"],"delivery_targets":[{"type":"agent_chat"},{"type":"connector","skill_id":"id","destination":"..."}]}',
      `Projeler: ${JSON.stringify(context.projects)}`,
      `MCP kaynakları: ${JSON.stringify(context.skills)}`,
      `Bellek kapsamları: ${JSON.stringify(context.memoryScopes)}`,
      `Kullanıcı tarifi: ${text}`,
    ].join('\n');
  }

  private parseDraft(
    raw: string,
    text: string,
    context: DraftContext,
  ): RuleDraft {
    const fenced = raw.match(/```(?:json)?\s*([\s\S]*?)```/);
    try {
      const value = JSON.parse((fenced ? fenced[1] : raw).trim()) as Record<
        string,
        unknown
      >;
      return this.draftFromModel(value, text, context);
    } catch {
      return this.fallback(
        text,
        'Taslak yanıtı anlaşılamadı; alanları elle düzenleyebilirsin.',
      );
    }
  }

  private draftFromModel(
    value: Record<string, unknown>,
    text: string,
    context: DraftContext,
  ): RuleDraft {
    const parsed = this.parseDraftTrigger(value.trigger_config, context);
    return {
      name:
        typeof value.name === 'string' && value.name.trim()
          ? value.name.trim()
          : text.slice(0, 60),
      prompt:
        typeof value.prompt === 'string' && value.prompt.trim()
          ? value.prompt.trim()
          : text,
      trigger_config: parsed.trigger,
      project_id: this.allowedProject(value.project_id, context),
      sources: this.withEventSource(
        this.allowedSources(value.source_keys, context),
        parsed.sourceSkillId,
      ),
      delivery_targets: this.allowedDelivery(value.delivery_targets, context),
      ...(parsed.warning ? { warning: parsed.warning } : {}),
    };
  }

  private parseDraftTrigger(
    value: unknown,
    context: DraftContext,
  ): {
    trigger: RuleDraft['trigger_config'];
    warning?: string;
    sourceSkillId?: string;
  } {
    if (this.isStatusConfig(value)) {
      return this.parseDraftStatus(value, context);
    }
    if (this.isEventConfig(value)) {
      return this.parseDraftEvent(value, context);
    }
    return {
      trigger: parseTriggerConfig('schedule', value) as ScheduleTriggerConfig,
    };
  }

  private isStatusConfig(
    value: unknown,
  ): value is Record<string, unknown> {
    return (
      typeof value === 'object' &&
      value !== null &&
      !Array.isArray(value) &&
      (value as { type?: unknown }).type === 'status'
    );
  }

  private parseDraftStatus(
    value: Record<string, unknown>,
    context: DraftContext,
  ): {
    trigger: RuleDraft['trigger_config'];
    warning?: string;
    sourceSkillId?: string;
  } {
    try {
      const status = parseTriggerConfig('status', value);
      if (!isStatusTrigger(status)) {
        return {
          trigger: FALLBACK_SCHEDULE,
          warning: 'Durum sorgusu anlaşılamadı; zamanlama olarak düzenle.',
        };
      }
      if (!context.skills.some((skill) => skill.id === status.source_skill_id)) {
        return {
          trigger: FALLBACK_SCHEDULE,
          warning: 'Durum kaynağı izinli değil; zamanlama olarak düzenle.',
        };
      }
      return { trigger: status, sourceSkillId: status.source_skill_id };
    } catch {
      return {
        trigger: FALLBACK_SCHEDULE,
        warning: 'Durum tetikleyicisi anlaşılamadı; zamanlama olarak düzenle.',
      };
    }
  }

  private isEventConfig(
    value: unknown,
  ): value is Record<string, unknown> {
    return (
      typeof value === 'object' &&
      value !== null &&
      !Array.isArray(value) &&
      (value as { type?: unknown }).type === 'event'
    );
  }

  private parseDraftEvent(
    value: Record<string, unknown>,
    context: DraftContext,
  ): {
    trigger: RuleDraft['trigger_config'];
    warning?: string;
    sourceSkillId?: string;
  } {
    try {
      const event = parseTriggerConfig('event', value);
      if (!isSourcedEventTrigger(event)) {
        return {
          trigger: FALLBACK_SCHEDULE,
          warning: 'Kaynaklı e-posta olayı yok; zamanlama olarak düzenle.',
        };
      }
      if (
        !context.skills.some((skill) => skill.id === event.source_skill_id)
      ) {
        return {
          trigger: FALLBACK_SCHEDULE,
          warning: 'Olay kaynağı izinli değil; zamanlama olarak düzenle.',
        };
      }
      return { trigger: event, sourceSkillId: event.source_skill_id };
    } catch {
      return {
        trigger: FALLBACK_SCHEDULE,
        warning: 'Olay tetikleyicisi anlaşılamadı; zamanlama olarak düzenle.',
      };
    }
  }

  private withEventSource(
    sources: RoutineSource[],
    skillId?: string,
  ): RoutineSource[] {
    if (!skillId) return sources;
    if (
      sources.some(
        (source) => source.type === 'skill' && source.skill_id === skillId,
      )
    ) {
      return sources;
    }
    return [{ type: 'skill', skill_id: skillId }, ...sources];
  }

  private allowedProject(value: unknown, context: DraftContext): number | null {
    return typeof value === 'number' &&
      context.projects.some((project) => project.id === value)
      ? value
      : null;
  }

  private allowedSources(
    value: unknown,
    context: DraftContext,
  ): RoutineSource[] {
    if (!Array.isArray(value)) return [];
    const allowedSkills = new Set(context.skills.map((skill) => skill.id));
    const allowedMemory = new Set(context.memoryScopes);
    const unique = new Set(
      value.filter((item): item is string => typeof item === 'string'),
    );
    return [...unique].flatMap((key): RoutineSource[] => {
      if (key === 'open_work') return [{ type: 'open_work' }];
      if (key.startsWith('skill:') && allowedSkills.has(key.slice(6)))
        return [{ type: 'skill', skill_id: key.slice(6) }];
      if (key.startsWith('memory:') && allowedMemory.has(key.slice(7)))
        return [{ type: 'memory', scope: key.slice(7) }];
      return [];
    });
  }

  private allowedDelivery(
    value: unknown,
    context: DraftContext,
  ): RoutineDeliveryTarget[] {
    if (!Array.isArray(value)) return [];
    const allowedSkills = new Set(context.skills.map((skill) => skill.id));
    const result: RoutineDeliveryTarget[] = [];
    const seen = new Set<string>();
    for (const item of value) {
      if (!item || typeof item !== 'object') continue;
      const target = item as Record<string, unknown>;
      if (
        target.type === 'agent_chat' &&
        !result.some((entry) => entry.type === 'agent_chat')
      )
        result.push({ type: 'agent_chat' });
      if (
        target.type === 'connector' &&
        typeof target.skill_id === 'string' &&
        allowedSkills.has(target.skill_id) &&
        typeof target.destination === 'string' &&
        target.destination.trim()
      ) {
        const key = `${target.skill_id}:${target.destination.trim()}`;
        if (seen.has(key)) continue;
        seen.add(key);
        result.push({
          type: 'connector',
          skill_id: target.skill_id,
          destination: target.destination.trim(),
        });
      }
    }
    return result;
  }

  private fallback(text: string, warning: string): RuleDraft {
    return {
      name: text.slice(0, 60),
      prompt: text,
      trigger_config: FALLBACK_SCHEDULE,
      project_id: null,
      sources: [],
      delivery_targets: [{ type: 'agent_chat' }],
      warning,
    };
  }
}

import { BadRequestException } from '@nestjs/common';
import { EMAIL_RECEIVED_EVENT } from './rule-schedule';
import { eventTriggerMatches, parseIncomingEvent } from './rule-event';
import { parseTriggerConfig } from './rule-validation';

describe('sourced event trigger parser', () => {
  it('parses an email.received config with optional trimmed filters', () => {
    expect(
      parseTriggerConfig('event', {
        type: 'event',
        name: EMAIL_RECEIVED_EVENT,
        source_skill_id: ' gmail ',
        filters: { sender: ' Alice@Example.com ', subject_contains: ' Fatura ' },
      }),
    ).toEqual({
      type: 'event',
      name: EMAIL_RECEIVED_EVENT,
      source_skill_id: 'gmail',
      filters: { sender: 'Alice@Example.com', subject_contains: 'Fatura' },
    });
  });

  it('keeps a legacy name-only event config unchanged', () => {
    expect(
      parseTriggerConfig('event', { type: 'event', name: ' task.finished ' }),
    ).toEqual({ type: 'event', name: 'task.finished' });
  });

  it.each([
    ['empty sender', { sender: '  ' }],
    ['unknown field', { sender: 'a@b.com', folder: 'inbox' }],
    ['unknown operator', { sender_contains: 'alice' }],
  ])('rejects %s filters', (_label, filters) => {
    expect(() =>
      parseTriggerConfig('event', {
        type: 'event',
        name: EMAIL_RECEIVED_EVENT,
        source_skill_id: 'gmail',
        filters,
      }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unsupported sourced event name', () => {
    expect(() =>
      parseTriggerConfig('event', {
        type: 'event',
        name: 'slack.message',
        source_skill_id: 'slack',
      }),
    ).toThrow(BadRequestException);
  });
});

describe('incoming event contract and matching', () => {
  const sourcedRule = {
    type: 'event',
    name: EMAIL_RECEIVED_EVENT,
    source_skill_id: 'gmail',
    filters: { sender: 'alice@example.com', subject_contains: 'fatura' },
  };
  const legacyRule = { type: 'event', name: 'task.finished' };
  const matchingPayload = {
    sender: 'Alice@Example.com',
    subject: 'Mart Faturası',
  };

  it('matches a sourced email event case-insensitively', () => {
    const incoming = parseIncomingEvent({
      name: EMAIL_RECEIVED_EVENT,
      source_skill_id: 'gmail',
      payload: matchingPayload,
    });
    expect(eventTriggerMatches(sourcedRule, incoming)).toBe(true);
  });

  it('matches an unfiltered sourced rule against a valid empty subject', () => {
    const incoming = parseIncomingEvent({
      name: EMAIL_RECEIVED_EVENT,
      source_skill_id: 'gmail',
      payload: { sender: 'alice@example.com', subject: '' },
    });
    expect(
      eventTriggerMatches(
        {
          type: 'event',
          name: EMAIL_RECEIVED_EVENT,
          source_skill_id: 'gmail',
        },
        incoming,
      ),
    ).toBe(true);
  });

  it('does not match sender or subject mismatches', () => {
    const incoming = parseIncomingEvent({
      name: EMAIL_RECEIVED_EVENT,
      source_skill_id: 'gmail',
      payload: { sender: 'bob@example.com', subject: 'Merhaba' },
    });
    expect(eventTriggerMatches(sourcedRule, incoming)).toBe(false);
  });

  it('does not let a sourced event fire a legacy rule or the reverse', () => {
    const sourcedIncoming = parseIncomingEvent({
      name: EMAIL_RECEIVED_EVENT,
      source_skill_id: 'gmail',
      payload: matchingPayload,
    });
    const legacyIncoming = parseIncomingEvent({ name: 'task.finished' });
    expect(
      eventTriggerMatches(
        { type: 'event', name: EMAIL_RECEIVED_EVENT },
        sourcedIncoming,
      ),
    ).toBe(false);
    expect(eventTriggerMatches(sourcedRule, legacyIncoming)).toBe(false);
    expect(eventTriggerMatches(legacyRule, legacyIncoming)).toBe(true);
  });

  it.each([
    ['null', null],
    ['undefined', undefined],
    ['array', []],
    ['string', 'email.received'],
  ])('rejects a %s event body', (_label, body) => {
    expect(() => parseIncomingEvent(body)).toThrow(BadRequestException);
  });

  it.each([
    ['null payload', null],
    ['array payload', []],
    ['missing sender', { subject: 'Mart' }],
    ['empty sender', { sender: '', subject: 'Mart' }],
    ['whitespace sender', { sender: '   ', subject: 'Mart' }],
    ['missing subject', { sender: 'alice@example.com' }],
    ['non-string subject', { sender: 'alice@example.com', subject: 1 }],
  ])('rejects a sourced email event with %s', (_label, payload) => {
    expect(() =>
      parseIncomingEvent({
        name: EMAIL_RECEIVED_EVENT,
        source_skill_id: 'gmail',
        payload,
      }),
    ).toThrow(BadRequestException);
  });

  it('accepts an empty email subject and trims only the sender', () => {
    expect(
      parseIncomingEvent({
        name: EMAIL_RECEIVED_EVENT,
        source_skill_id: 'gmail',
        payload: { sender: ' Alice@Example.com ', subject: '' },
      }),
    ).toEqual({
      name: EMAIL_RECEIVED_EVENT,
      sourceSkillId: 'gmail',
      payload: { sender: 'Alice@Example.com', subject: '' },
    });
  });

  it('keeps only sender and subject from an email payload', () => {
    expect(
      parseIncomingEvent({
        name: EMAIL_RECEIVED_EVENT,
        source_skill_id: 'gmail',
        payload: {
          sender: ' Alice@Example.com ',
          subject: 'Mart Faturası',
          body: 'gizli içerik',
          html: '<p>gizli</p>',
        },
      }),
    ).toEqual({
      name: EMAIL_RECEIVED_EVENT,
      sourceSkillId: 'gmail',
      payload: { sender: 'Alice@Example.com', subject: 'Mart Faturası' },
    });
  });

  it('rejects a legacy event whose payload is not an object', () => {
    expect(() =>
      parseIncomingEvent({ name: 'task.finished', payload: [] }),
    ).toThrow(BadRequestException);
  });

  it('rejects an unsupported sourced incoming event', () => {
    expect(() =>
      parseIncomingEvent({
        name: 'calendar.updated',
        source_skill_id: 'gmail',
        payload: { sender: 'a', subject: 'b' },
      }),
    ).toThrow(BadRequestException);
  });
});

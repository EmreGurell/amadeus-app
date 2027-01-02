import http from 'node:http';
import https from 'node:https';
import type { IncomingHttpHeaders } from 'node:http';
import { Logger } from '@nestjs/common';
import type { Request, RequestHandler, Response } from 'express';
import type { RequestIdentity } from './devices/auth-identity';
import { gatewayAuthHeaders, gatewayUrl } from './gateway-client';
import { phoneHost } from './host-validation';

// Remote desktops reach the server's gateway through the backend (S1, Hermes
// model): one address, one session, and the gateway token never leaves the
// server. This runs before the body parsers (main.ts), so request and response
// bodies stream through untouched: chat turns are long NDJSON responses and
// attachments are raw uploads.
//
// The owner's session reaches every gateway route. A paired device (M1) gets a
// narrow allowlist instead: chat turns and their approvals, nothing that
// reconfigures the server. The legacy service token is not accepted at all.
//
// Opt-in: AMADEUS_GATEWAY_PROXY=on on a server; on a Mac whose phone has a way
// in, AMADEUS_PHONE_HOST turns it on. The Mac's own desktop talks to the local
// gateway directly.
export const GATEWAY_PROXY_PREFIX = '/gateway';

export interface SessionAuthenticator {
  authenticateSessionToken(token: string): RequestIdentity | undefined;
}

// The backend's own chat rows (ChatService). A paired device reaches every
// chat through the backend's chat routes (no per-device ownership), so a
// device's conversation_id is bound to a chat when that chat's row exists.
export interface ChatConversations {
  chatSessionExists(id: number): boolean;
}

// What the gateway needs from a client. Everything else (cookies, the client's
// own Authorization, forwarding headers) stays behind.
const FORWARDED_REQUEST_HEADERS = [
  'accept',
  'content-type',
  'content-length',
  'content-disposition',
  'idempotency-key',
  'x-filename',
  'last-event-id',
];

const logger = new Logger('GatewayProxy');

// A limit turn's id as the gateway names it (internal/httpapi/chat_resume.go
// chatResumeLimitTurnPattern).
const GATEWAY_TURN_ID = 'turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})';
const RESUME_PATH = new RegExp(`^/v1/chat/resumes/${GATEWAY_TURN_ID}$`);

// Method and path (without the query) a paired device may call. Segment
// wildcards match exactly one non-empty segment; every other gateway route
// stays owner-only.
const DEVICE_ALLOWLIST: ReadonlyArray<readonly [string, RegExp]> = [
  ['POST', /^\/v1\/chat\/stream$/],
  ['GET', /^\/v1\/chat\/turns$/],
  ['GET', /^\/v1\/chat\/turns\/[^/]+\/events$/],
  ['POST', /^\/v1\/chat\/turns\/[^/]+\/(?:cancel|ack)$/],
  ['POST', /^\/v1\/harness\/approvals\/[^/]+$/],
  // Answering the model's question (AskUserQuestion); checked by deviceAnswerBody.
  ['POST', /^\/v1\/harness\/approvals\/[^/]+\/answer$/],
  // A chat's approval mode while a turn runs (the owner's choice, 2027-01-02:
  // the phone may do what the desktop does). GET resolves the chat's gateway
  // id; the POST body is checked by deviceApprovalModeBody.
  ['GET', /^\/v1\/chat\/approval-mode$/],
  ['POST', /^\/v1\/chat\/approval-mode$/],
  ['GET', /^\/v1\/chat\/subagents$/],
  // Stopping one sub-agent from the phone: scoped to a sub-agent room and its invited agent (the gateway
  // answers 404 for anything else). The general turn interrupt route stays owner-only.
  ['POST', /^\/v1\/rooms\/[^/]+\/agents\/[^/]+\/interrupt$/],
  // Group chats, read-only: the list and one room's messages. Writing into a
  // room, inviting and closing stay owner-only.
  ['GET', /^\/v1\/rooms$/],
  ['GET', /^\/v1\/rooms\/[^/]+\/messages$/],
  ['GET', /^\/v1\/chat\/attachment-capabilities$/],
  // Version and capability discovery (G8 compatibility gate); carries no user data.
  ['GET', /^\/v1\/meta$/],
  // The read-only model catalog (brand and account in the query).
  ['GET', /^\/v1\/models$/],
  // Attaching a file to a chat: the upload is checked by deviceUploadRefusal,
  // and the gateway lets the device attach only what it uploaded itself.
  ['POST', /^\/v1\/attachments$/],
  // A device removes its own unsent file, and shows an image the assistant made.
  // Release (which deletes sent files) stays the owner's.
  ['DELETE', /^\/v1\/attachments\/(?!release$)[A-Za-z0-9_-]{1,64}$/],
  ['GET', /^\/v1\/attachments\/(?!release$)[A-Za-z0-9_-]{1,64}$/],
  // Reading the vault by meaning (read-only; the gateway never returns an
  // excluded path and embeds only with a model on the server itself).
  ['POST', /^\/v1\/vault\/search$/],
  ['GET', /^\/v1\/vault\/search\/status$/],
  // Reading the owner's notes and what the bots remember (H4.4d; the owner's
  // choice, 2026-12-25). Read-only: writing, undoing, the list of changes and
  // the folder's place stay owner-only, here and in the gateway.
  ['GET', /^\/v1\/vault\/browse$/],
  ['GET', /^\/v1\/notes\/(?:file|search|links)$/],
  ['GET', /^\/v1\/harness\/memory$/],
  // Automatic resume owned by the server's gateway (VPS-3): a device reads
  // every intent, turns one on or off and cancels it, like it lists and
  // cancels every turn. The id must be a gateway turn id; the PUT body is
  // checked by deviceResumeUpdateBody (never the unattended permission), the
  // DELETE body must be empty.
  ['GET', /^\/v1\/chat\/resumes$/],
  ['PUT', RESUME_PATH],
  ['DELETE', RESUME_PATH],
];

export function deviceMayCall(method: string, rest: string): boolean {
  const [path] = rest.split('?', 1);
  return DEVICE_ALLOWLIST.some(
    ([allowed, pattern]) => allowed === method && pattern.test(path),
  );
}

const DEVICE_BODY_LIMIT = 4 * 1024 * 1024;

// A device upload: the same 20 MiB the gateway allows, declared up front, with
// a name and a type from a short list. The gateway checks the content against
// them again; this refuses the rest before a byte is read.
const DEVICE_UPLOAD_LIMIT = 20 * 1024 * 1024;
const DEVICE_UPLOAD_NAME_BYTES = 240;
// Images and PDFs must declare their own type (or none in particular); a text
// file's declared type varies by platform (text/markdown, text/x-markdown,
// text/comma-separated-values...) and the gateway ignores it, reading the
// content as UTF-8 instead, so any type is taken for those.
const DEVICE_UPLOAD_TYPES: Readonly<Record<string, readonly string[] | 'any'>> =
  {
    png: ['image/png'],
    jpg: ['image/jpeg'],
    jpeg: ['image/jpeg'],
    webp: ['image/webp'],
    gif: ['image/gif'],
    pdf: ['application/pdf'],
    txt: 'any',
    md: 'any',
    json: 'any',
    csv: 'any',
  };

interface Refusal {
  status: number;
  code: string;
  message: string;
}

function singleHeader(headers: IncomingHttpHeaders, name: string) {
  const value = headers[name];
  return typeof value === 'string' ? value : undefined;
}

// The name the gateway will use: X-Filename when it is there, else the
// filename of Content-Disposition (RFC 5987 `filename*` first, as Go's
// mime.ParseMediaType does). Undefined when neither gives one.
function declaredFilename(headers: IncomingHttpHeaders): string | undefined {
  const plain = singleHeader(headers, 'x-filename');
  if (plain) return plain;
  const disposition = singleHeader(headers, 'content-disposition');
  if (!disposition) return undefined;
  const extended = /;\s*filename\*\s*=\s*([^;\s]+)/i.exec(disposition);
  if (extended) {
    const parts = /^utf-8'[^']*'(.*)$/i.exec(extended[1]);
    if (!parts) return undefined;
    try {
      return decodeURIComponent(parts[1]);
    } catch {
      return undefined;
    }
  }
  const quoted = /;\s*filename\s*=\s*"([^"\\]*)"/i.exec(disposition);
  if (quoted) return quoted[1];
  return /;\s*filename\s*=\s*([^;\s"]+)/i.exec(disposition)?.[1];
}

/** The validated name of a device's upload, or null when it is not acceptable. */
export function deviceUploadName(headers: IncomingHttpHeaders): string | null {
  const name = declaredFilename(headers);
  if (
    !name ||
    Buffer.byteLength(name) > DEVICE_UPLOAD_NAME_BYTES ||
    // eslint-disable-next-line no-control-regex
    /[\u0000-\u001f\u007f/\\]/.test(name) ||
    name.includes('\ufffd')
  ) {
    return null;
  }
  return name;
}

/** Why a device's upload is refused before it is forwarded, or null. */
export function deviceUploadRefusal(
  headers: IncomingHttpHeaders,
): Refusal | null {
  const length = singleHeader(headers, 'content-length');
  if (length === undefined || !/^\d{1,10}$/.test(length) || +length < 1) {
    return {
      status: 411,
      code: 'length_required',
      message: 'an upload must declare its size',
    };
  }
  if (+length > DEVICE_UPLOAD_LIMIT) {
    return {
      status: 413,
      code: 'payload_too_large',
      message: 'attachment exceeds the 20 MB limit',
    };
  }
  const name = deviceUploadName(headers);
  if (!name) {
    return {
      status: 400,
      code: 'invalid_filename',
      message: 'the file name must be a plain name of at most 240 bytes',
    };
  }
  const dot = name.lastIndexOf('.');
  const extension = dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
  const allowed = Object.hasOwn(DEVICE_UPLOAD_TYPES, extension)
    ? DEVICE_UPLOAD_TYPES[extension]
    : undefined;
  const type = (singleHeader(headers, 'content-type') ?? '')
    .split(';', 1)[0]
    .trim()
    .toLowerCase();
  if (
    !allowed ||
    (allowed !== 'any' &&
      !allowed.includes(type) &&
      type !== 'application/octet-stream')
  ) {
    return {
      status: 415,
      code: 'unsupported_media_type',
      message: 'this file type is not accepted from a device',
    };
  }
  return null;
}

// RFC 5987 attr-char: encodeURIComponent also leaves ! ' ( ) * alone, which
// Go's media-type parser does not accept in a parameter value.
function encodeFilename(name: string): string {
  return encodeURIComponent(name).replace(
    /[!'()*]/g,
    (char) => `%${char.charCodeAt(0).toString(16).toUpperCase()}`,
  );
}

/** The body, or null when it grows past the limit. */
function readBoundedBody(req: Request, limit: number): Promise<Buffer | null> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    let size = 0;
    let over = false;
    req.on('data', (chunk: Buffer) => {
      size += chunk.length;
      if (size > limit) over = true;
      else chunks.push(chunk);
    });
    req.on('end', () => resolve(over ? null : Buffer.concat(chunks)));
    req.on('error', reject);
    req.on('aborted', () => reject(new Error('aborted')));
  });
}

function parseObject(body: Buffer): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(body.toString('utf8'));
    return typeof parsed === 'object' &&
      parsed !== null &&
      !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

// The gateway decodes with Go's encoding/json, which matches keys without
// regard to case (and folds a few non-ASCII letters onto ASCII ones) and keeps
// the first of a repeated key where JavaScript keeps the last. A check done
// here on a key spelled differently would not be the value the gateway acts
// on, so such spellings are refused, and what is forwarded is the re-encoded
// object: one value per key, no repeats.
function hasAmbiguousKey(parsed: Record<string, unknown>, guarded: string) {
  return Object.keys(parsed).some(
    (key) =>
      // eslint-disable-next-line no-control-regex
      /[^\u0000-\u007f]/.test(key) ||
      (key !== guarded && key.toLowerCase() === guarded),
  );
}

// Same limit as the gateway's maxPlanNoteRunes (internal/httpapi/harness.go).
const MAX_PLAN_NOTE_CHARS = 2000;

/**
 * A device answers an approval as the desktop does: "once", "always" or
 * "deny". "always" widens what the agent may do later without asking; the
 * owner opened it to devices (2027-01-02): the phone asks for Face ID first,
 * and a lost device can be revoked. "session" is sent by no client and stays
 * closed. For a plan approval the owner chose (2026-11-01) to let a
 * device send what the desktop sends, since a lost device can be revoked: a
 * "mode" (default | acceptEdits) with "once", a note in "message" (at most
 * 2000 code points, as the gateway counts them) with "deny". Nothing else is
 * allowed; an empty mode or message is refused too. Whether the approval is a
 * plan at all is unknown here, so the gateway keeps refusing mode and message
 * on any other approval. Returns the body to forward, or null.
 */
export function deviceDecisionBody(body: Buffer): Buffer | null {
  const parsed = parseObject(body);
  if (!parsed) return null;
  if (
    Object.keys(parsed).some(
      (key) => key !== 'decision' && key !== 'mode' && key !== 'message',
    )
  ) {
    return null;
  }
  const { decision, mode, message } = parsed;
  if (decision !== 'once' && decision !== 'always' && decision !== 'deny') {
    return null;
  }
  if (mode !== undefined) {
    if (decision !== 'once') return null;
    if (mode !== 'default' && mode !== 'acceptEdits') return null;
  }
  if (message !== undefined) {
    if (decision !== 'deny' || typeof message !== 'string') return null;
    if (message === '' || [...message].length > MAX_PLAN_NOTE_CHARS) {
      return null;
    }
  }
  return Buffer.from(JSON.stringify(parsed));
}

// Same limits as the gateway's AskUserQuestion (internal/harness/tools/ask_user_question.go).
const MAX_QUESTIONS = 4;
const MAX_QUESTION_CHARS = 1000;
const MAX_ANSWERS_PER_QUESTION = 5;
const MAX_ANSWER_CHARS = 2000;
// The gateway's maxQuestionAnswerBody (internal/httpapi/chat_question.go).
const MAX_ANSWER_BODY_BYTES = 256 * 1024;

// Go's unicode.IsSpace, which strings.TrimSpace trims by. Not JavaScript's
// trim(): that one also trims U+FEFF and keeps U+0085.
const GO_SPACE =
  '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000';
const GO_TRIM = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, 'g');
const goTrimSpace = (s: string) => s.replace(GO_TRIM, '');

// The gateway's answerValue: trimmed first, then counted in code points
// (Go runes), not UTF-16 units.
const answerText = (value: unknown) => {
  if (typeof value !== 'string') return false;
  const trimmed = goTrimSpace(value);
  return trimmed !== '' && [...trimmed].length <= MAX_ANSWER_CHARS;
};

const PLUGIN_ID = /^[A-Za-z0-9_.:-]{1,128}$/;

function installedAnswerBody(parsed: Record<string, unknown>): Buffer | null {
  const installed = parsed.installed;
  if (Object.keys(parsed).length !== 1) return null;
  if (typeof installed !== 'object' || installed === null || Array.isArray(installed)) return null;
  const inner = installed as Record<string, unknown>;
  const innerKeys = Object.keys(inner);
  if (innerKeys.length !== 1 || innerKeys[0] !== 'plugin_id') return null;
  const id = inner.plugin_id;
  if (typeof id !== 'string' || !PLUGIN_ID.test(id)) return null;
  return Buffer.from(JSON.stringify({ installed: { plugin_id: id } }));
}

/**
 * A device answers the model's question the way the desktop does: either
 * {"answers": {<question>: <text> | [<text>, ...]}} ("dismissed" absent or
 * false) or {"dismissed": true}, one JSON object of at most 256 KiB, nothing
 * else - the same bodies the gateway's answer endpoint accepts (and, for a
 * plugin install card, {"installed": {"plugin_id": "..."}} alone). Answering grants nothing - the model only reads it - so a
 * device may send the whole answer; the shape is bounded here and checked
 * against the questions by the gateway. Returns the body to forward, or null.
 */
export function deviceAnswerBody(body: Buffer): Buffer | null {
  if (body.length > MAX_ANSWER_BODY_BYTES) return null;
  const parsed = parseObject(body);
  if (!parsed) return null;
  const keys = Object.keys(parsed);
  // A plugin install card (H8.2-4) is answered with exactly
  // {"installed": {"plugin_id": "..."}}; the gateway reads the plugin from the
  // store and checks it against the card, so only the shape is checked here.
  if ('installed' in parsed) return installedAnswerBody(parsed);
  if (keys.some((key) => key !== 'answers' && key !== 'dismissed')) return null;
  if (!('answers' in parsed)) {
    return parsed.dismissed === true
      ? Buffer.from(JSON.stringify(parsed))
      : null;
  }
  // With answers, "dismissed" may only be absent or false, as the gateway takes it.
  if ('dismissed' in parsed && parsed.dismissed !== false) return null;
  const answers = parsed.answers;
  if (
    typeof answers !== 'object' ||
    answers === null ||
    Array.isArray(answers)
  ) {
    return null;
  }
  const entries = Object.entries(answers as Record<string, unknown>);
  if (entries.length === 0 || entries.length > MAX_QUESTIONS) return null;
  for (const [question, value] of entries) {
    if (question === '' || [...question].length > MAX_QUESTION_CHARS) {
      return null;
    }
    if (Array.isArray(value)) {
      if (value.length === 0 || value.length > MAX_ANSWERS_PER_QUESTION) {
        return null;
      }
      if (!value.every(answerText)) return null;
    } else if (!answerText(value)) {
      return null;
    }
  }
  return Buffer.from(JSON.stringify(parsed));
}

// The gateway's journalIDPattern (internal/httpapi/chat_journal.go): a
// client_message_id must look like this.
const JOURNAL_ID = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;
// The only conversation id a client sends: chat-<the chat's number on this
// server's backend> (desktop chat-journal-ids.ts, mobile chat-session).
const CONVERSATION_ID = /^chat-[1-9][0-9]{0,15}$/;
// The id of the gateway's own resume message (resume:<limit turn>): a device
// may not send it, so it can never stand in for that message in the journal.
const RESUME_MESSAGE_ID = /^resume:/i;

// The keys of a device's chat turn that are checked here; a spelling the
// gateway would also take for one of them is refused.
const STREAM_GUARDED_KEYS = [
  'approval_mode',
  'auto_resume',
  'conversation_id',
  'client_message_id',
];

// The gateway's approval modes (internal/agents ValidApprovalMode).
const APPROVAL_MODES: readonly unknown[] = ['ask', 'auto_risky', 'full_auto'];

/**
 * A device changes a chat's approval mode with exactly {"session_id": <id>,
 * "mode": "ask" | "auto_risky" | "full_auto"}. Returns the body to forward,
 * or null.
 */
export function deviceApprovalModeBody(body: Buffer): Buffer | null {
  const parsed = parseObject(body);
  if (!parsed || Object.keys(parsed).length !== 2) return null;
  const { session_id: session, mode } = parsed;
  if (typeof session !== 'string' || session === '') return null;
  if (!APPROVAL_MODES.includes(mode)) return null;
  return Buffer.from(JSON.stringify({ session_id: session, mode }));
}

/**
 * A device's chat turn runs in one of the gateway's approval modes, or in its
 * default when none is named. The automatic-resume fields
 * (VPS-3) are let through only in their own shape: auto_resume a boolean,
 * conversation_id chat-<number>, client_message_id a journal id that is not
 * the gateway's own resume:<turn>. Unparseable bodies are refused rather than
 * guessed at. Returns the body to forward, or null.
 */
export function deviceStreamBody(body: Buffer): Buffer | null {
  const parsed = parseObject(body);
  if (!parsed) return null;
  if (STREAM_GUARDED_KEYS.some((key) => hasAmbiguousKey(parsed, key))) {
    return null;
  }
  const mode = parsed.approval_mode;
  if (
    !(mode === undefined || mode === null || mode === '') &&
    !APPROVAL_MODES.includes(mode)
  ) {
    return null;
  }
  const {
    auto_resume: autoResume,
    conversation_id: conversation,
    client_message_id: message,
  } = parsed;
  if (autoResume !== undefined && typeof autoResume !== 'boolean') return null;
  if (
    conversation !== undefined &&
    (typeof conversation !== 'string' || !CONVERSATION_ID.test(conversation))
  ) {
    return null;
  }
  if (
    message !== undefined &&
    (typeof message !== 'string' ||
      !JOURNAL_ID.test(message) ||
      RESUME_MESSAGE_ID.test(message))
  ) {
    return null;
  }
  return Buffer.from(JSON.stringify(parsed));
}

/**
 * Whether a device turn that passed deviceStreamBody names a chat it may
 * write to: no conversation_id at all, or chat-<n> where <n> is an existing
 * chat row on this backend. Without the lookup, or when it fails, the turn is
 * refused: a device must not write into another conversation's journal.
 */
export function deviceConversationBound(
  checked: Buffer,
  chats: ChatConversations | undefined,
): boolean {
  const conversation = parseObject(checked)?.conversation_id;
  if (conversation === undefined) return true;
  if (typeof conversation !== 'string' || !CONVERSATION_ID.test(conversation)) {
    return false;
  }
  const id = Number(conversation.slice('chat-'.length));
  if (!Number.isSafeInteger(id) || !chats) return false;
  try {
    return chats.chatSessionExists(id) === true;
  } catch {
    return false;
  }
}

// The gateway reads at most this much of a resume change
// (internal/httpapi/chat_resume.go readChatResumeUpdate).
const MAX_RESUME_BODY_BYTES = 4 * 1024;

/**
 * The keys of a JSON object's top level, in order and with repeats, as
 * written (escapes decoded). Null when the text is not one JSON object.
 */
export function topLevelKeys(text: string): string[] | null {
  if (!parseObject(Buffer.from(text))) return null;
  const keys: string[] = [];
  let depth = 0;
  let expectKey = false;
  for (let i = 0; i < text.length; i += 1) {
    const char = text[i];
    if (char === '"') {
      let end = i + 1;
      while (text[end] !== '"') end += text[end] === '\\' ? 2 : 1;
      if (depth === 1 && expectKey) {
        keys.push(JSON.parse(text.slice(i, end + 1)) as string);
        expectKey = false;
      }
      i = end;
    } else if (char === '{' || char === '[') {
      depth += 1;
      expectKey = char === '{' && depth === 1;
    } else if (char === '}' || char === ']') {
      depth -= 1;
    } else if (char === ',' && depth === 1) {
      expectKey = true;
    }
  }
  return keys;
}

/**
 * A device turns a server-owned automatic resume on or off: exactly
 * {"enabled": <bool>, "revision": <non-negative integer>}, at most 4 KiB, each
 * key once and spelled exactly so. The unattended permission (an approval-free
 * chat resumed with nobody there) is the owner's alone: a body that names it
 * in any spelling or with any value, null and repeats included, is refused
 * here, before the gateway's own 403. Returns the body to forward, or null.
 */
export function deviceResumeUpdateBody(body: Buffer): Buffer | null {
  if (body.length > MAX_RESUME_BODY_BYTES) return null;
  const keys = topLevelKeys(body.toString('utf8'));
  if (!keys || keys.length !== 2) return null;
  if (keys.some((key) => key.toLowerCase().includes('unattended'))) return null;
  if (new Set(keys).size !== keys.length) return null;
  if (!keys.every((key) => key === 'enabled' || key === 'revision')) {
    return null;
  }
  const parsed = parseObject(body)!;
  const { enabled, revision } = parsed;
  if (typeof enabled !== 'boolean') return null;
  if (
    typeof revision !== 'number' ||
    !Number.isSafeInteger(revision) ||
    revision < 0
  ) {
    return null;
  }
  return Buffer.from(JSON.stringify({ enabled, revision }));
}

interface BodyRule {
  check: (body: Buffer) => Buffer | null;
  reason: string;
  message: string;
}

function deviceBodyRule(method: string, rest: string): BodyRule | null {
  const path = rest.split('?', 1)[0];
  if (method === 'GET' && path === '/v1/chat/resumes') {
    return {
      check: (body) => (body.length === 0 ? body : null),
      reason: 'resume_list',
      message: 'listing automatic resumes takes no body',
    };
  }
  if (method === 'PUT' && RESUME_PATH.test(path)) {
    return {
      check: deviceResumeUpdateBody,
      reason: 'resume_update',
      message: 'a device may only turn an automatic resume on or off',
    };
  }
  if (method === 'DELETE' && RESUME_PATH.test(path)) {
    return {
      check: (body) => (body.length === 0 ? body : null),
      reason: 'resume_cancel',
      message: 'cancelling an automatic resume takes no body',
    };
  }
  if (method !== 'POST') return null;
  if (path === '/v1/chat/stream') {
    return {
      check: deviceStreamBody,
      reason: 'turn_body',
      message: 'this chat turn carries something a device may not send',
    };
  }
  if (path === '/v1/chat/approval-mode') {
    return {
      check: deviceApprovalModeBody,
      reason: 'approval_mode',
      message: 'the approval mode must be ask, auto_risky or full_auto',
    };
  }
  if (path === '/v1/vault/search') {
    return {
      // A search is a small JSON object; the proxy never carries more.
      check: (body) => (parseObject(body) ? body : null),
      reason: 'search_body',
      message: 'a vault search must be a small JSON object',
    };
  }
  if (/^\/v1\/harness\/approvals\/[^/]+\/answer$/.test(path)) {
    return {
      check: deviceAnswerBody,
      reason: 'answer',
      message: 'a question is answered with answers or dismissed only',
    };
  }
  if (path.startsWith('/v1/harness/approvals/')) {
    return {
      check: deviceDecisionBody,
      reason: 'decision',
      message: 'devices may only answer once, always or deny',
    };
  }
  return null;
}

const HOP_BY_HOP_RESPONSE_HEADERS = new Set([
  'connection',
  'keep-alive',
  'proxy-authenticate',
  'proxy-authorization',
  'te',
  'trailer',
  'transfer-encoding',
  'upgrade',
  'set-cookie',
]);

function fail(res: Response, status: number, code: string, message: string) {
  res.status(status).json({ statusCode: status, code, message });
}

/** The path and query after `/gateway`, or null when the URL is not ours. */
function pathAfterPrefix(url: string): string | null {
  if (!url.startsWith(GATEWAY_PROXY_PREFIX)) return null;
  const rest = url.slice(GATEWAY_PROXY_PREFIX.length);
  return rest.startsWith('/') || rest.startsWith('?') ? rest || '/' : null;
}

/** A path that could leave the gateway's route space is refused, not cleaned. */
function unsafePath(rest: string): boolean {
  const [path] = rest.split('?', 1);
  if (!path.startsWith('/') || path.startsWith('//') || path.includes('\\')) {
    return true;
  }
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(rest)) return true;
  if (/%(?:2f|5c)/i.test(path)) return true;
  let segments: string[];
  try {
    segments = path.split('/').map((segment) => decodeURIComponent(segment));
  } catch {
    return true;
  }
  return segments.some((segment) => segment === '.' || segment === '..');
}

function bearerOf(headers: IncomingHttpHeaders): string | null {
  const header = headers.authorization;
  const prefix = 'Bearer ';
  return typeof header === 'string' && header.startsWith(prefix)
    ? header.slice(prefix.length)
    : null;
}

// The gateway takes this header as the caller's identity, so it is set here,
// after the device is authenticated, and a client's own is never forwarded.
const DEVICE_ID_HEADER = 'x-amadeus-device-id';

function upstreamHeaders(
  req: Request,
  identity: RequestIdentity,
  uploadName?: string,
): http.OutgoingHttpHeaders {
  const headers: http.OutgoingHttpHeaders = {};
  for (const name of FORWARDED_REQUEST_HEADERS) {
    const value = req.headers[name];
    if (value !== undefined) headers[name] = value;
  }
  if (identity.kind === 'device') headers[DEVICE_ID_HEADER] = identity.id;
  if (uploadName !== undefined) {
    // The gateway is handed exactly the name that was checked, in one
    // unambiguous form, whichever header the client used.
    delete headers['x-filename'];
    headers['content-disposition'] =
      `attachment; filename*=UTF-8''${encodeFilename(uploadName)}`;
  }
  return { ...headers, ...gatewayAuthHeaders() };
}

export function gatewayProxyMiddleware(
  auth: SessionAuthenticator,
  env: NodeJS.ProcessEnv = process.env,
  chats?: ChatConversations,
  // The phone link opens the door for as long as it is on (src/phone-link).
  linkOn: () => boolean = () => false,
): RequestHandler {
  const enabled =
    env.AMADEUS_GATEWAY_PROXY?.toLowerCase() === 'on' ||
    phoneHost(env.AMADEUS_PHONE_HOST) !== null;
  return (req, res, next) => {
    const rest = enabled || linkOn() ? pathAfterPrefix(req.url) : null;
    if (rest === null) {
      next();
      return;
    }

    // The owner's session, or a paired device on the allowlist. The legacy
    // service token and reviewer tokens resolve to other kinds and stay out.
    const token = bearerOf(req.headers);
    const identity = token ? auth.authenticateSessionToken(token) : undefined;
    if (identity?.kind !== 'user' && identity?.kind !== 'device') {
      fail(res, 401, 'unauthorized', 'missing or invalid session token');
      return;
    }
    let uploadName: string | undefined;
    if (unsafePath(rest)) {
      fail(res, 400, 'invalid_path', 'invalid gateway path');
      return;
    }
    if (identity.kind === 'device') {
      const allowed = deviceMayCall(req.method, rest);
      // The query can carry ids and cursors; the log keeps method and path.
      logger.log(
        `device ${JSON.stringify(identity.name)} ${allowed ? 'called' : 'refused'} ${req.method} ${rest.split('?', 1)[0]}`,
      );
      if (!allowed) {
        fail(res, 403, 'forbidden', 'this route is not open to devices');
        return;
      }
      const isUpload =
        req.method === 'POST' && rest.split('?', 1)[0] === '/v1/attachments';
      const refusal = isUpload ? deviceUploadRefusal(req.headers) : null;
      if (isUpload && !refusal) uploadName = deviceUploadName(req.headers)!;
      if (refusal) {
        logger.log(
          `device ${JSON.stringify(identity.name)} refused upload: ${refusal.code}`,
        );
        fail(res, refusal.status, refusal.code, refusal.message);
        return;
      }
    }

    const forward = (body?: Buffer): void => {
      let target: URL;
      try {
        target = new URL(gatewayUrl());
      } catch {
        fail(res, 502, 'gateway_unreachable', 'gateway address is invalid');
        return;
      }
      if (target.protocol !== 'http:' && target.protocol !== 'https:') {
        fail(res, 502, 'gateway_unreachable', 'gateway address is invalid');
        return;
      }

      const transport = target.protocol === 'https:' ? https : http;
      const upstream = transport.request(
        {
          protocol: target.protocol,
          // http.request wants an IPv6 literal without the URL's brackets.
          hostname: target.hostname.replace(/^\[|\]$/g, ''),
          port: target.port || undefined,
          method: req.method,
          path: `${target.pathname.replace(/\/+$/, '')}${rest}`,
          headers: body
            ? // A re-encoded body has its own length.
              {
                ...upstreamHeaders(req, identity, uploadName),
                'content-length': body.length,
              }
            : upstreamHeaders(req, identity, uploadName),
        },
        (answer) => {
          const status = answer.statusCode ?? 502;
          // The gateway has no redirects; one would leak its internal address.
          if (status >= 300 && status < 400) {
            answer.resume();
            fail(
              res,
              502,
              'gateway_unreachable',
              'unexpected gateway redirect',
            );
            return;
          }
          // A 401 here is the gateway refusing the server's own token, a server
          // misconfiguration. Relayed as is, the client would take it for an
          // expired session and sign the user out.
          if (status === 401) {
            answer.resume();
            fail(
              res,
              502,
              'gateway_rejected_credentials',
              'gateway refused the server credential',
            );
            return;
          }
          const headers: http.OutgoingHttpHeaders = {};
          for (const [name, value] of Object.entries(answer.headers)) {
            if (!HOP_BY_HOP_RESPONSE_HEADERS.has(name)) headers[name] = value;
          }
          // Reverse proxies in front of the server must not buffer a live turn.
          headers['x-accel-buffering'] = 'no';
          res.writeHead(status, headers);
          res.flushHeaders();
          answer.pipe(res);
          answer.on('error', () => res.destroy());
        },
      );

      upstream.on('error', () => {
        if (!res.headersSent) {
          fail(res, 502, 'gateway_unreachable', 'gateway unreachable');
        } else {
          res.destroy();
        }
      });
      // A client that goes away ends the upstream request too: the gateway sees
      // the same disconnect it would on a direct connection.
      res.on('close', () => {
        if (!res.writableFinished) upstream.destroy();
      });
      if (body) upstream.end(body);
      else req.pipe(upstream);
    };

    const bodyRule =
      identity.kind === 'device' ? deviceBodyRule(req.method, rest) : null;
    if (bodyRule) {
      // Some device routes are only open for some bodies (see the rules). The
      // body is small JSON, so it is read and checked before it is forwarded.
      let checked: Buffer | null;
      readBoundedBody(req, DEVICE_BODY_LIMIT).then(
        (body) => {
          if (!body) {
            fail(res, 413, 'payload_too_large', 'request body is too large');
          } else if (!(checked = bodyRule.check(body))) {
            logger.log(
              `device ${JSON.stringify(identity.name)} refused ${req.method} ${rest.split('?', 1)[0]}: ${bodyRule.reason}`,
            );
            fail(res, 403, 'forbidden', bodyRule.message);
          } else if (
            bodyRule.check === deviceStreamBody &&
            !deviceConversationBound(checked, chats)
          ) {
            logger.log(
              `device ${JSON.stringify(identity.name)} refused ${req.method} ${rest.split('?', 1)[0]}: conversation`,
            );
            fail(
              res,
              403,
              'forbidden',
              'conversation_id does not name a chat on this server',
            );
          } else {
            forward(checked);
          }
        },
        () => {
          if (!res.headersSent)
            fail(res, 400, 'bad_request', 'unreadable body');
        },
      );
      return;
    }
    forward();
  };
}

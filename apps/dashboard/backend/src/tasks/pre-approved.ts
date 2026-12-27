import { BadRequestException } from '@nestjs/common';

// Mirrors the harness's deliberately conservative IsSimpleCommand boundary.
// This is only an early warning: the gateway remains the authority that
// decides whether a concrete bash call can reuse a standing permission.
export function isSimpleCommand(command: string): boolean {
  if (command.trim() !== command || command.length === 0) return false;
  if (/[^ \t\p{L}\p{N}\p{M}_./:=,+%@'"-]/u.test(command)) return false;

  const tokens: string[] = [];
  let token = '';
  let tokenStarted = false;
  let quote = '';
  for (const char of command) {
    if (quote) {
      if (char === quote) quote = '';
      else token += char;
      continue;
    }
    if (char === "'" || char === '"') {
      quote = char;
      tokenStarted = true;
    } else if (char === ' ' || char === '\t') {
      if (!tokenStarted) continue;
      if (token.length === 0) return false;
      tokens.push(token);
      token = '';
      tokenStarted = false;
    } else {
      token += char;
      tokenStarted = true;
    }
  }
  if (quote || (tokenStarted && token.length === 0)) return false;
  if (tokenStarted) tokens.push(token);
  return tokens.length > 0 && !tokens[0].includes('=');
}

export function parsePreApproved(value: unknown): string[] {
  if (value === undefined) return [];
  if (!Array.isArray(value)) {
    throw new BadRequestException(
      'pre_approved boş olmayan string değerlerden oluşan bir liste olmalı',
    );
  }
  const entries = value as unknown[];
  if (
    entries.some((entry) => typeof entry !== 'string' || entry.length === 0)
  ) {
    throw new BadRequestException(
      'pre_approved boş olmayan string değerlerden oluşan bir liste olmalı',
    );
  }
  return entries.map((entry) => entry as string);
}

export function preApprovalWarnings(signatures: readonly string[]): string[] {
  return signatures
    .filter(
      (signature) =>
        // "Bash:" is the current tool name, "bash:" the pre-H1.2 spelling.
        /^[Bb]ash:/.test(signature) &&
        !isSimpleCommand(signature.slice('bash:'.length)),
    )
    .map(
      (signature) =>
        `${signature}: basit olmayan bash çağrıları ön-onayı kullanamaz ve çalışırken yeniden onay ister`,
    );
}

/* eslint-disable no-control-regex -- control characters are exactly what these checks look for */
import { BadRequestException } from '@nestjs/common';
import type { ConnectionDescription } from './plugin-mcp';

export const MAX_VALUE_CHARS = 8192;

// The values a person typed for a connection's fields: known names only, plain
// one-line text. Never echoes a value in an error, only the field name.
export function readConnectionValues(
  description: ConnectionDescription,
  sent: unknown = {},
): Record<string, string> {
  if (!sent || typeof sent !== 'object' || Array.isArray(sent))
    throw new BadRequestException('values nesne olmalı.');
  const names = new Set(description.fields.map((f) => f.name));
  const values: Record<string, string> = {};
  for (const [name, value] of Object.entries(sent)) {
    if (!names.has(name))
      throw new BadRequestException(
        `Bilinmeyen değer adı: ${name.slice(0, 60)}`,
      );
    // A leading $SECRET: would read as a reference to a stored secret.
    if (
      typeof value !== 'string' ||
      value.length > MAX_VALUE_CHARS ||
      /[\x00-\x1f\x7f]/.test(value) ||
      value.startsWith('$SECRET:')
    ) {
      throw new BadRequestException(`Geçersiz değer: ${name}`);
    }
    values[name] = value;
  }
  return values;
}

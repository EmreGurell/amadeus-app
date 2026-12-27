import { BadRequestException } from '@nestjs/common';
import { createHash } from 'node:crypto';

// M12 avatar contract limits. The PNG is a client-rendered square avatar;
// the backend never decodes pixels, it only checks the signature and the
// IHDR header (no image dependency on purpose).
export const AVATAR_MIN_PX = 32;
export const AVATAR_MAX_PX = 512;
export const AVATAR_MAX_IMAGE_BYTES = 256 * 1024;
export const AVATAR_MAX_SOURCE_BYTES = 256 * 1024;
export const AVATAR_MIME = 'image/png';
const SOURCE_SYSTEM_PATTERN = /^[a-z0-9-]{1,64}$/;
const BASE64_PATTERN = /^[A-Za-z0-9+/]*={0,2}$/;
// Largest base64 text that can still decode to <= AVATAR_MAX_IMAGE_BYTES;
// checked before decoding so an oversized body is rejected without
// allocating its decoded copy.
const MAX_BASE64_LENGTH = Math.ceil(AVATAR_MAX_IMAGE_BYTES / 3) * 4;

const PNG_SIGNATURE = Buffer.from([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
]);
// signature(8) + IHDR length(4) + type(4) + data(13) + crc(4)
const PNG_MIN_BYTES = 33;

export interface PutAvatarInput {
  image?: { mime?: unknown; base64?: unknown } | null;
  source?: { system?: unknown; data?: unknown } | null;
}

export interface ValidatedAvatar {
  image: Buffer;
  rev: string;
  sourceSystem: string | null;
  sourceJson: string | null;
}

// readPngSize reads width/height from the first chunk, which the PNG spec
// requires to be IHDR (13 data bytes, big-endian width at 16, height at 20).
// Returns null for anything that isn't a PNG with a well-formed IHDR start.
export function readPngSize(
  bytes: Buffer,
): { width: number; height: number } | null {
  if (bytes.length < PNG_MIN_BYTES) return null;
  if (!bytes.subarray(0, 8).equals(PNG_SIGNATURE)) return null;
  if (bytes.readUInt32BE(8) !== 13) return null;
  if (bytes.toString('latin1', 12, 16) !== 'IHDR') return null;
  return { width: bytes.readUInt32BE(16), height: bytes.readUInt32BE(20) };
}

export function avatarRev(image: Buffer): string {
  return createHash('sha256').update(image).digest('hex').slice(0, 16);
}

export function validateAvatarInput(
  body: PutAvatarInput | null | undefined,
): ValidatedAvatar {
  const image = body?.image;
  if (image == null || typeof image !== 'object') {
    throw new BadRequestException('image zorunlu');
  }
  if (image.mime !== AVATAR_MIME) {
    throw new BadRequestException('image.mime image/png olmalı');
  }
  const base64 = image.base64;
  if (typeof base64 !== 'string' || base64.length === 0) {
    throw new BadRequestException('image.base64 boş olamaz');
  }
  if (base64.length > MAX_BASE64_LENGTH) {
    throw new BadRequestException('PNG 256 KiB sınırını aşıyor');
  }
  if (base64.length % 4 !== 0 || !BASE64_PATTERN.test(base64)) {
    throw new BadRequestException('image.base64 geçersiz');
  }
  const bytes = Buffer.from(base64, 'base64');
  if (bytes.length > AVATAR_MAX_IMAGE_BYTES) {
    throw new BadRequestException('PNG 256 KiB sınırını aşıyor');
  }
  const size = readPngSize(bytes);
  if (!size) {
    throw new BadRequestException(
      'Geçerli bir PNG değil (imza ya da IHDR bozuk)',
    );
  }
  if (size.width !== size.height) {
    throw new BadRequestException('Avatar kare olmalı');
  }
  if (size.width < AVATAR_MIN_PX || size.width > AVATAR_MAX_PX) {
    throw new BadRequestException(
      `Avatar boyutu ${AVATAR_MIN_PX}-${AVATAR_MAX_PX} piksel arasında olmalı`,
    );
  }

  let sourceSystem: string | null = null;
  let sourceJson: string | null = null;
  const source = body?.source;
  if (source != null) {
    if (typeof source !== 'object' || Array.isArray(source)) {
      throw new BadRequestException('source nesne ya da null olmalı');
    }
    const serialized = JSON.stringify(source);
    if (Buffer.byteLength(serialized, 'utf8') > AVATAR_MAX_SOURCE_BYTES) {
      throw new BadRequestException('source 256 KiB sınırını aşıyor');
    }
    if (
      typeof source.system !== 'string' ||
      !SOURCE_SYSTEM_PATTERN.test(source.system)
    ) {
      throw new BadRequestException(
        'source.system geçersiz - ^[a-z0-9-]{1,64}$ olmalı',
      );
    }
    sourceSystem = source.system;
    // data is opaque: stored verbatim, never interpreted by the backend.
    sourceJson = source.data === undefined ? null : JSON.stringify(source.data);
  }

  return { image: bytes, rev: avatarRev(bytes), sourceSystem, sourceJson };
}

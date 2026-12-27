import { BadRequestException } from '@nestjs/common';

const FLOAT32_BYTES = 4;

export function normalizeVector(value: unknown): number[] {
  if (!Array.isArray(value) || value.length === 0) {
    throw new BadRequestException('Vektör boş olmayan sayı dizisi olmalı');
  }
  let scale = 0;
  for (const component of value) {
    if (typeof component !== 'number' || !Number.isFinite(component)) {
      throw new BadRequestException('Vektör yalnız sonlu sayılar içermeli');
    }
    scale = Math.max(scale, Math.abs(component));
  }
  if (scale === 0) throw new BadRequestException('Vektör normu sıfır olamaz');
  // Scaling first also handles finite values whose squared norm overflows.
  const scaled = value.map((component: number) => component / scale);
  const norm = Math.sqrt(scaled.reduce((sum, component) => sum + component * component, 0));
  return scaled.map((component) => component / norm);
}

export function encodeVector(vector: number[]): Buffer {
  const blob = Buffer.alloc(vector.length * FLOAT32_BYTES);
  vector.forEach((component, index) => blob.writeFloatLE(component, index * FLOAT32_BYTES));
  return blob;
}

export function decodeVector(blob: Buffer): number[] {
  if (blob.length % FLOAT32_BYTES !== 0) throw new Error('Invalid vector blob');
  return Array.from({ length: blob.length / FLOAT32_BYTES }, (_, index) => blob.readFloatLE(index * FLOAT32_BYTES));
}

export function vectorDot(blob: Buffer, vector: number[]): number {
  if (blob.length !== vector.length * FLOAT32_BYTES) return Number.NEGATIVE_INFINITY;
  let score = 0;
  for (let index = 0; index < vector.length; index += 1) {
    score += blob.readFloatLE(index * FLOAT32_BYTES) * vector[index];
  }
  return score;
}

export function assertModelKey(value: unknown): asserts value is string {
  if (typeof value !== 'string' || value.trim().length === 0) {
    throw new BadRequestException('model_key zorunludur');
  }
}

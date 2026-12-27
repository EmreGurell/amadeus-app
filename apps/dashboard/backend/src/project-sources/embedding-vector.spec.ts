import { BadRequestException } from '@nestjs/common';
import { decodeVector, encodeVector, normalizeVector, vectorDot } from './embedding-vector';

describe('embedding vectors', () => {
  it('normalizes and stores float32 little-endian blobs', () => {
    const normalized = normalizeVector([3, 4]);
    expect(normalized).toEqual([0.6, 0.8]);
    const blob = encodeVector(normalized);
    expect(blob).toHaveLength(8);
    expect(blob.readFloatLE(0)).toBeCloseTo(0.6);
    expect(blob.readFloatLE(4)).toBeCloseTo(0.8);
    expect(decodeVector(blob)[0]).toBeCloseTo(0.6);
    expect(vectorDot(blob, normalized)).toBeCloseTo(1);
    expect(vectorDot(blob, [1])).toBe(-Infinity);
    expect(() => decodeVector(Buffer.alloc(3))).toThrow('Invalid vector blob');
  });

  it.each([null, {}, [], [0, 0], [NaN], [Infinity], [-Infinity], ['1']])('rejects invalid vector %p with 400', (value) => {
    expect(() => normalizeVector(value)).toThrow(BadRequestException);
  });

  it('handles very large and very small finite norms', () => {
    expect(normalizeVector([Number.MAX_VALUE, Number.MAX_VALUE])[0]).toBeCloseTo(Math.SQRT1_2);
    expect(normalizeVector([Number.MIN_VALUE, 0])).toEqual([1, 0]);
  });
});

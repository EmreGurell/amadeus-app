import assert from 'node:assert/strict';
import test from 'node:test';
import { assertSecureServerUrl } from './validation.ts';

test('accepts https and strips a trailing slash', () => {
  assert.equal(assertSecureServerUrl('https://amadeus.example.com/'), 'https://amadeus.example.com');
});

test('accepts plain http only for localhost, 127.0.0.1 and the Android emulator host alias', () => {
  assert.equal(assertSecureServerUrl('http://127.0.0.1:8899'), 'http://127.0.0.1:8899');
  assert.equal(assertSecureServerUrl('http://localhost:8899'), 'http://localhost:8899');
  assert.equal(assertSecureServerUrl('http://10.0.2.2:3100'), 'http://10.0.2.2:3100');
  assert.throws(() => assertSecureServerUrl('http://10.0.2.3:3100'));
  assert.throws(() => assertSecureServerUrl('http://10.0.2.20:3100'));
});

test('rejects plain http for a non-local host', () => {
  assert.throws(() => assertSecureServerUrl('http://amadeus.example.com'), /HTTPS/);
});

test('says in Turkish what is wrong with a missing or broken address', () => {
  assert.throws(() => assertSecureServerUrl(' '), /Sunucu adresini yaz/);
  assert.throws(() => assertSecureServerUrl('amadeus'), /geçersiz/);
});

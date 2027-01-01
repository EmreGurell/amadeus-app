import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { initiate, respond } from './noise';

interface Vector {
  init_prologue: string;
  init_psks: string[];
  init_ephemeral: string;
  resp_ephemeral: string;
  handshake_hash: string;
  messages: { payload: string; ciphertext: string }[];
}
// Published test vector (cacophony, as shipped with the `snow` library).
const vector = JSON.parse(
  readFileSync(join(__dirname, 'noise-vector.json'), 'utf8'),
) as Vector;
const hex = (text: string) => Buffer.from(text, 'hex');

describe('noise NNpsk0', () => {
  it('matches the published vector byte for byte, both ways', () => {
    const shared = {
      psk: hex(vector.init_psks[0]),
      prologue: hex(vector.init_prologue),
    };
    const [first, second, ...rest] = vector.messages;
    const caller = initiate(
      { ...shared, ephemeral: hex(vector.init_ephemeral) },
      hex(first.payload),
    );
    expect(caller.message.toString('hex')).toBe(first.ciphertext);
    const answer = respond(
      { ...shared, ephemeral: hex(vector.resp_ephemeral) },
      caller.message,
      hex(second.payload),
    );
    expect(answer.reply.toString('hex')).toBe(second.ciphertext);
    expect(answer.payload.toString('hex')).toBe(first.payload);
    const done = caller.finish(answer.reply);
    expect(done.payload.toString('hex')).toBe(second.payload);
    expect(done.session.handshakeHash.toString('hex')).toBe(
      vector.handshake_hash,
    );
    expect(answer.session.handshakeHash.toString('hex')).toBe(
      vector.handshake_hash,
    );
    rest.forEach((message, index) => {
      const [from, to] =
        index % 2 === 0
          ? [done.session, answer.session]
          : [answer.session, done.session];
      const sealed = from.send.encrypt(hex(message.payload));
      expect(sealed.toString('hex')).toBe(message.ciphertext);
      expect(to.receive.decrypt(sealed).toString('hex')).toBe(message.payload);
    });
  });

  const shared = { psk: Buffer.alloc(32, 7), prologue: Buffer.from('p') };
  const connect = () => {
    const caller = initiate(shared);
    const answer = respond(shared, caller.message);
    return { phone: caller.finish(answer.reply).session, mac: answer.session };
  };

  it('refuses a caller with another key or another prologue', () => {
    expect(() =>
      respond(
        shared,
        initiate({ ...shared, psk: Buffer.alloc(32, 8) }).message,
      ),
    ).toThrow();
    expect(() =>
      respond(
        shared,
        initiate({ ...shared, prologue: Buffer.from('q') }).message,
      ),
    ).toThrow();
  });

  it('refuses a changed, repeated, dropped or reflected message', () => {
    const changed = connect();
    const sealed = changed.phone.send.encrypt(Buffer.from('hello'));
    sealed[0] ^= 1;
    expect(() => changed.mac.receive.decrypt(sealed)).toThrow();

    const repeated = connect();
    const once = repeated.phone.send.encrypt(Buffer.from('hello'));
    repeated.mac.receive.decrypt(once);
    expect(() => repeated.mac.receive.decrypt(once)).toThrow();

    const dropped = connect();
    dropped.phone.send.encrypt(Buffer.from('lost'));
    expect(() =>
      dropped.mac.receive.decrypt(
        dropped.phone.send.encrypt(Buffer.from('next')),
      ),
    ).toThrow();

    const reflected = connect();
    expect(() =>
      reflected.phone.receive.decrypt(
        reflected.phone.send.encrypt(Buffer.from('x')),
      ),
    ).toThrow();
  });

  it('refuses a low-order public key', () => {
    const caller = initiate(shared);
    const answer = respond(shared, caller.message);
    const reply = Buffer.from(answer.reply);
    reply.fill(0, 0, 32);
    expect(() => caller.finish(reply)).toThrow();
  });
});

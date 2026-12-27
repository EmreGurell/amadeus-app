import { createDb, type DrizzleDb } from '../db/client';
import { chatMessages } from '../db/schema';
import { EventsService } from '../events/events.service';
import { ChatService } from './chat.service';

// H7.2d: `input.source` of a text row is the backend's claim, not the client's.
describe('the automation source of a text message', () => {
  let db: DrizzleDb;
  let service: ChatService;
  const source = { kind: 'automation', id: 7, name: 'Derleme' };

  beforeEach(() => {
    db = createDb(':memory:');
    service = new ChatService(db, new EventsService(db));
  });
  afterEach(() => db.$client.close());

  const sessionWithResult = () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'cli', title: 'T' });
    db.insert(chatMessages).values([
      { chat_session_id: session.id, seq: 0, kind: 'user', text: 'merhaba' },
      { chat_session_id: session.id, seq: 1, kind: 'text', text: 'sonuç', stable_id: 'routine-result:5', input: JSON.stringify({ source }) },
    ]).run();
    return session;
  };
  const sourceOf = (id: number, seq: number) => {
    const row = service.getMessages(id).find((_, index) => index === seq)!;
    return row.input as { source?: unknown } | undefined;
  };

  it('drops a source a client writes on its own text row', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'cli', title: 'T' });
    service.replaceMessages(session.id, [
      { kind: 'text', text: 'sahte', input: { source, other: 1 } },
      { id: 'routine-result:99', kind: 'text', text: 'sahte kimlikli', input: { source } },
    ]);
    expect(sourceOf(session.id, 0)).toEqual({ other: 1 });
    expect(sourceOf(session.id, 1) ?? {}).not.toHaveProperty('source');
  });

  it('keeps the source of a result row the backend wrote, when the open chat saves it again', () => {
    const session = sessionWithResult();
    const [user, result] = service.getMessages(session.id);
    const head = service.replaceMessages(session.id, [user, { ...result, input: { source } }, { kind: 'text', text: 'devam' }]);
    expect(head.count).toBe(3);
    expect(sourceOf(session.id, 1)).toEqual({ source });
    expect(sourceOf(session.id, 2) ?? {}).not.toHaveProperty('source');
  });

  it('drops a changed source on a real result id and a real source on another row', () => {
    const session = sessionWithResult();
    const [user, result] = service.getMessages(session.id);
    service.replaceMessages(session.id, [
      user,
      { ...result, input: { source: { ...source, name: 'Başka' } } },
      { kind: 'text', text: 'kopya', id: 'x', input: { source } },
    ]);
    expect(sourceOf(session.id, 1) ?? {}).not.toHaveProperty('source');
    expect(sourceOf(session.id, 2) ?? {}).not.toHaveProperty('source');
  });

  it('leaves the notice of another kind alone', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'cli', title: 'T' });
    service.replaceMessages(session.id, [{ kind: 'user_notice', text: 'haber', input: { source } }]);
    expect(sourceOf(session.id, 0)).toEqual({ source });
  });
});

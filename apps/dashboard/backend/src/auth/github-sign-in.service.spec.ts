import { SignInOptionsController } from './provider-auth.controller';
import {
  ConflictException,
  NotFoundException,
  ServiceUnavailableException,
  UnauthorizedException,
} from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { userIdentities, users } from '../db/schema';
import { AuthService, NO_PASSWORD } from './auth.service';
import { GithubSignInService, suggestUsername } from './github-sign-in.service';

type Reply = { status?: number; body: unknown };

function fakeGithub() {
  const calls: { url: string; init: RequestInit }[] = [];
  const replies: Record<string, Reply[]> = {
    'https://github.com/login/device/code': [],
    'https://github.com/login/oauth/access_token': [],
    'https://api.github.com/user': [],
  };
  const fetchImpl = (url: string, init: RequestInit) => {
    calls.push({ url, init });
    const next = replies[url].shift();
    if (!next) throw new Error(`unexpected call ${url}`);
    return Promise.resolve(
      new Response(JSON.stringify(next.body), { status: next.status ?? 200 }),
    );
  };
  const device = () =>
    replies['https://github.com/login/device/code'].push({
      body: {
        device_code: 'device-fixture',
        user_code: 'ABCD-1234',
        verification_uri: 'https://github.com/login/device',
        expires_in: 900,
        interval: 5,
      },
    });
  const token = (body: unknown) =>
    replies['https://github.com/login/oauth/access_token'].push({ body });
  const user = (body: unknown, status = 200) =>
    replies['https://api.github.com/user'].push({ body, status });
  return { calls, fetchImpl, device, token, user, replies };
}

describe('GithubSignInService', () => {
  let db: DrizzleDb;
  let auth: AuthService;
  let gh: ReturnType<typeof fakeGithub>;
  let service: GithubSignInService;
  const t0 = new Date('2026-10-20T10:00:00.000Z').getTime();
  const password = 'correct horse battery';

  beforeEach(() => {
    process.env.GITHUB_OAUTH_CLIENT_ID = 'test-client';
    db = createDb(':memory:');
    auth = new AuthService(db);
    gh = fakeGithub();
    service = new GithubSignInService(db, auth, gh.fetchImpl);
  });
  afterEach(() => {
    delete process.env.GITHUB_OAUTH_CLIENT_ID;
    db.$client.close();
  });

  it('is off, and says so, on a server without its own OAuth app', async () => {
    delete process.env.GITHUB_OAUTH_CLIENT_ID;
    const google = { clientId: () => undefined } as never;
    expect(new SignInOptionsController(google).options()).toEqual({
      google: false,
      github: false,
    });
    await expect(service.start('login')).rejects.toThrow('ayarlı değil');
  });

  async function approved(
    intent: 'login' | 'setup' | 'link',
    account = { id: 4242, login: 'Octo_Cat' },
    owner?: string,
  ) {
    gh.device();
    const started = await service.start(intent, owner, t0);
    gh.token({ access_token: 'gho_fixture', token_type: 'bearer' });
    gh.user(account);
    return {
      started,
      result: await service.poll(started.flow_id, 'Amadeus desktop', owner, t0),
    };
  }

  it('asks GitHub for no scope and never sends a client secret', async () => {
    gh.device();
    const started = await service.start('login', undefined, t0);
    expect(started).toEqual(
      expect.objectContaining({ user_code: 'ABCD-1234', interval: 5 }),
    );
    gh.token({ error: 'authorization_pending' });
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0),
    ).resolves.toEqual({
      status: 'pending',
    });
    for (const call of gh.calls) {
      const body = String(call.init.body);
      expect(body).not.toContain('client_secret');
    }
    expect(
      new URLSearchParams(String(gh.calls[0].init.body)).get('scope'),
    ).toBe('');
  });

  it('first run: verified GitHub account creates a passwordless user after the username is confirmed', async () => {
    const { started, result } = await approved('setup');
    expect(result).toEqual({
      status: 'verified',
      suggested_username: 'octo_cat',
    });
    // Polling again does not hit GitHub; the username step is still pending.
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0),
    ).resolves.toEqual({
      status: 'verified',
      suggested_username: 'octo_cat',
    });
    const session = service.completeSetup(
      started.flow_id,
      ' Ada ',
      'Amadeus desktop',
      t0,
    );
    expect(session.user.username).toBe('ada');
    expect(auth.authenticateSessionToken(session.token, new Date(t0))).toEqual(
      expect.objectContaining({ kind: 'user', id: session.user.id }),
    );
    expect(db.select().from(users).get()!.password_hash).toBe(NO_PASSWORD);
    expect(db.select().from(userIdentities).all()).toEqual([
      expect.objectContaining({
        provider: 'github',
        subject: '4242',
        handle: 'Octo_Cat',
      }),
    ]);
    expect(auth.account(session.user.id)).toEqual(
      expect.objectContaining({
        has_password: false,
        providers: [{ provider: 'github', handle: 'Octo_Cat' }],
      }),
    );
    // The flow is spent and password login cannot guess the empty password.
    expect(() =>
      service.completeSetup(started.flow_id, 'ada', undefined, t0),
    ).toThrow(NotFoundException);
    expect(() =>
      auth.login({ username: 'ada', password: NO_PASSWORD }),
    ).toThrow(UnauthorizedException);
  });

  it('first-run setup is refused once an account exists', async () => {
    const { started } = await approved('setup');
    auth.setup({ username: 'owner', password }, new Date(t0));
    expect(() =>
      service.completeSetup(started.flow_id, 'ada', undefined, t0),
    ).toThrow(ConflictException);
    expect(db.select().from(userIdentities).all()).toEqual([]);
  });

  it('signs a linked account in and refuses an unlinked one without creating anything', async () => {
    const owner = auth.setup({ username: 'owner', password }, new Date(t0));
    expect((await approved('login')).result).toEqual({ status: 'not_linked' });
    expect(db.select().from(users).all()).toHaveLength(1);

    expect((await approved('link', undefined, owner.user.id)).result).toEqual({
      status: 'linked',
    });
    const { result } = await approved('login');
    expect(result).toEqual(expect.objectContaining({ status: 'signed_in' }));
    if (result.status !== 'signed_in') throw new Error('unreachable');
    expect(result.session.user).toEqual(owner.user);
    expect(
      auth.authenticateSessionToken(result.session.token, new Date(t0))?.id,
    ).toBe(owner.user.id);
  });

  it('link flows answer only to their owner and a GitHub account cannot belong to two users', async () => {
    const owner = auth.setup({ username: 'owner', password }, new Date(t0));
    gh.device();
    const started = await service.start('link', owner.user.id, t0);
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0),
    ).rejects.toThrow(NotFoundException);
    await expect(
      service.poll(started.flow_id, undefined, 'someone-else', t0),
    ).rejects.toThrow(NotFoundException);

    db.insert(users)
      .values({
        id: 'other',
        username: 'other',
        password_hash: NO_PASSWORD,
        created_at: new Date(t0),
        updated_at: new Date(t0),
      })
      .run();
    db.insert(userIdentities)
      .values({
        provider: 'github',
        subject: '4242',
        user_id: 'other',
        handle: null,
        created_at: new Date(t0),
      })
      .run();
    expect((await approved('link', undefined, owner.user.id)).result).toEqual({
      status: 'linked_elsewhere',
    });
    expect(auth.account(owner.user.id).providers).toEqual([]);
  });

  it('unlink keeps the last sign-in method of a passwordless account', async () => {
    const { started } = await approved('setup');
    const session = service.completeSetup(
      started.flow_id,
      'ada',
      undefined,
      t0,
    );
    expect(() => service.unlink(session.user.id)).toThrow(ConflictException);
    auth.setPassword(session.user.id, { password });
    service.unlink(session.user.id);
    expect(auth.account(session.user.id)).toEqual(
      expect.objectContaining({ has_password: true, providers: [] }),
    );
    expect(auth.login({ username: 'ada', password }).user.id).toBe(
      session.user.id,
    );
  });

  it.each([
    [{ error: 'access_denied' }, 'denied'],
    [{ error: 'expired_token' }, 'expired'],
    [{ error: 'something_new' }, 'error'],
  ])(
    'maps GitHub reply %p to %s and forgets the flow',
    async (reply, status) => {
      gh.device();
      const started = await service.start('login', undefined, t0);
      gh.token(reply);
      await expect(
        service.poll(started.flow_id, undefined, undefined, t0),
      ).resolves.toEqual({ status });
      await expect(
        service.poll(started.flow_id, undefined, undefined, t0 + 60_000),
      ).rejects.toThrow(NotFoundException);
    },
  );

  it('respects the poll interval and slow_down without calling GitHub early', async () => {
    gh.device();
    const started = await service.start('login', undefined, t0);
    gh.token({ error: 'slow_down' });
    await service.poll(started.flow_id, undefined, undefined, t0);
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0 + 9_000),
    ).resolves.toEqual({ status: 'pending' });
    expect(gh.calls).toHaveLength(2);
  });

  it('a GitHub /user failure is an error, not a sign-in', async () => {
    auth.setup({ username: 'owner', password }, new Date(t0));
    gh.device();
    const started = await service.start('login', undefined, t0);
    gh.token({ access_token: 'gho_fixture' });
    gh.user({ message: 'Bad credentials' }, 401);
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0),
    ).resolves.toEqual({ status: 'error' });
  });

  it('bounds the number of open flows and rejects odd verification URLs', async () => {
    for (let i = 0; i < 20; i++) {
      gh.device();
      await service.start('login', undefined, t0);
    }
    await expect(service.start('login', undefined, t0)).rejects.toThrow(
      ServiceUnavailableException,
    );
    // Expired flows are pruned before the bound is checked.
    gh.replies['https://github.com/login/device/code'].push({
      body: {
        device_code: 'd',
        user_code: 'u',
        verification_uri: 'https://evil.example/device',
        expires_in: 900,
        interval: 5,
      },
    });
    await expect(
      service.start('login', undefined, t0 + 901_000),
    ).rejects.toThrow(ServiceUnavailableException);
  });

  it('cancel frees the slot and the flow can no longer sign in', async () => {
    gh.device();
    const started = await service.start('login', undefined, t0);
    service.cancel(started.flow_id);
    await expect(
      service.poll(started.flow_id, undefined, undefined, t0),
    ).rejects.toThrow(NotFoundException);
  });

  it('a link cancelled while GitHub answers links nothing', async () => {
    const owner = auth.setup({ username: 'owner', password }, new Date(t0));
    let release!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    const slow = new GithubSignInService(db, auth, async (url, init) => {
      if (url === 'https://api.github.com/user') await gate;
      return gh.fetchImpl(url, init);
    });
    gh.device();
    const started = await slow.start('link', owner.user.id, t0);
    gh.token({ access_token: 'gho_fixture' });
    gh.user({ id: 4242, login: 'octo' });
    const result = slow.poll(started.flow_id, undefined, owner.user.id, t0);
    await new Promise((resolve) => setImmediate(resolve));
    slow.cancel(started.flow_id);
    release();
    await expect(result).resolves.toEqual({ status: 'expired' });
    expect(db.select().from(userIdentities).all()).toEqual([]);
  });

  it('counts starts still waiting on GitHub against the bound', async () => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    const slow = new GithubSignInService(db, auth, async (url, init) => {
      await gate;
      return gh.fetchImpl(url, init);
    });
    for (let i = 0; i < 30; i++) gh.device();
    const starts = Array.from({ length: 30 }, () =>
      slow.start('login', undefined, t0).then(
        () => 'ok',
        () => 'refused',
      ),
    );
    release();
    const results = await Promise.all(starts);
    expect(results.filter((r) => r === 'ok')).toHaveLength(20);
    expect(results.filter((r) => r === 'refused')).toHaveLength(10);
  });

  it.each([
    ['Octo_Cat', 'octo_cat'],
    ['-dash-first', 'dash-first'],
    ['a', 'amadeus'],
    [null, 'amadeus'],
    ['x'.repeat(40), 'x'.repeat(32)],
    ['ends-with-dash-', 'ends-with-dash'],
  ])('suggests a valid username for %p', (handle, expected) => {
    expect(suggestUsername(handle)).toBe(expected);
  });
});

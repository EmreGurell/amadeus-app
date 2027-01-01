import { Logger } from '@nestjs/common';
import { NestFactory } from '@nestjs/core';
import { configureApp } from './app.config';
import { AuthService } from './auth/auth.service';
import { bootstrap } from './main';
import { hostValidationMiddleware } from './host-validation';
import type { Request, Response } from 'express';

jest.mock('@nestjs/core', () => ({ NestFactory: { create: jest.fn() } }));
jest.mock('./app.module', () => ({ AppModule: class {} }));
jest.mock('./app.config', () => ({ configureApp: jest.fn() }));

describe('bootstrap listen address', () => {
  const previous = {
    PORT: process.env.PORT,
    AMADEUS_BIND_HOST: process.env.AMADEUS_BIND_HOST,
    AMADEUS_TASKS_TOKEN: process.env.AMADEUS_TASKS_TOKEN,
    AMADEUS_PUBLIC_HOSTS: process.env.AMADEUS_PUBLIC_HOSTS,
  };

  beforeEach(() => {
    jest.clearAllMocks();
    delete process.env.AMADEUS_PUBLIC_HOSTS;
  });

  afterEach(() => {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    jest.restoreAllMocks();
  });

  it('passes the safe local host to listen and logs the bound address', async () => {
    process.env.PORT = '4321';
    delete process.env.AMADEUS_BIND_HOST;
    delete process.env.AMADEUS_TASKS_TOKEN;
    const auth = { setupRequired: jest.fn().mockReturnValue(true) };
    const app = {
      use: jest.fn(),
      getHttpServer: () => ({}),
      listen: jest.fn().mockResolvedValue(undefined),
      get: jest.fn().mockReturnValue(auth),
    };
    jest.mocked(NestFactory.create).mockResolvedValue(app as never);
    const log = jest.spyOn(Logger, 'log').mockImplementation(() => {});

    await bootstrap();

    expect(configureApp).toHaveBeenCalledWith(app);
    expect(app.use).toHaveBeenCalledWith(expect.any(Function));
    expect(app.use.mock.invocationCallOrder[0]).toBeLessThan(
      jest.mocked(configureApp).mock.invocationCallOrder[0],
    );
    const middleware = app.use.mock.calls[0][0] as ReturnType<
      typeof hostValidationMiddleware
    >;
    const next = jest.fn();
    const response = { status: jest.fn().mockReturnThis(), json: jest.fn() };
    middleware(
      {
        headers: { host: 'evil.example' },
        rawHeaders: ['Host', 'evil.example'],
      } as Request,
      response as unknown as Response,
      next,
    );
    expect(response.status).toHaveBeenCalledWith(400);
    expect(next).not.toHaveBeenCalled();
    expect(app.get).toHaveBeenCalledWith(AuthService);
    expect(auth.setupRequired).toHaveBeenCalled();
    expect(app.listen).toHaveBeenCalledWith('4321', '127.0.0.1');
    expect(log).toHaveBeenCalledWith(
      'Backend listening on 127.0.0.1:4321',
      'Bootstrap',
    );
  });

  it.each([false, true])(
    'checks persisted account state before a non-loopback bind (setupRequired=%s)',
    async (setupRequired) => {
      process.env.AMADEUS_BIND_HOST = '0.0.0.0';
      process.env.AMADEUS_PUBLIC_HOSTS = 'localhost';
      delete process.env.AMADEUS_TASKS_TOKEN;
      const app = {
        use: jest.fn(),
        get: jest.fn().mockReturnValue({ setupRequired: () => setupRequired }),
        getHttpServer: () => ({}),
        listen: jest.fn().mockResolvedValue(undefined),
        close: jest.fn().mockResolvedValue(undefined),
      };
      jest.mocked(NestFactory.create).mockResolvedValue(app as never);
      jest.spyOn(Logger, 'log').mockImplementation();
      if (setupRequired) {
        await expect(bootstrap()).rejects.toThrow('before account setup');
        expect(app.close).toHaveBeenCalledTimes(1);
        expect(app.listen).not.toHaveBeenCalled();
      } else {
        await bootstrap();
        expect(app.listen).toHaveBeenCalledWith(expect.anything(), '0.0.0.0');
        expect(app.close).not.toHaveBeenCalled();
      }
    },
  );

  it('applies the public hostname allowlist on a non-loopback bind', async () => {
    process.env.AMADEUS_BIND_HOST = '0.0.0.0';
    process.env.AMADEUS_PUBLIC_HOSTS = 'api.example, other.example';
    const app = {
      use: jest.fn(),
      get: jest.fn().mockReturnValue({ setupRequired: () => false }),
      getHttpServer: () => ({}),
      listen: jest.fn().mockResolvedValue(undefined),
    };
    jest.mocked(NestFactory.create).mockResolvedValue(app as never);
    jest.spyOn(Logger, 'log').mockImplementation();
    await bootstrap();
    const middleware = app.use.mock.calls[0][0] as ReturnType<
      typeof hostValidationMiddleware
    >;
    for (const [host, accepted] of [
      ['api.example:3100', true],
      ['other.example', true],
      ['evil.example', false],
      ['localhost:3100', false],
    ] as const) {
      const next = jest.fn();
      const response = { status: jest.fn().mockReturnThis(), json: jest.fn() };
      middleware(
        { headers: { host }, rawHeaders: ['Host', host] } as Request,
        response as unknown as Response,
        next,
      );
      expect(next).toHaveBeenCalledTimes(accepted ? 1 : 0);
      if (!accepted) expect(response.status).toHaveBeenCalledWith(400);
    }
  });

  it.each([undefined, ''])(
    'closes without listening on a non-loopback bind without AMADEUS_PUBLIC_HOSTS (%p)',
    async (configured) => {
      process.env.AMADEUS_BIND_HOST = '0.0.0.0';
      if (configured === undefined) delete process.env.AMADEUS_PUBLIC_HOSTS;
      else process.env.AMADEUS_PUBLIC_HOSTS = configured;
      const app = {
        get: jest.fn().mockReturnValue({ setupRequired: () => false }),
        close: jest.fn().mockResolvedValue(undefined),
        listen: jest.fn(),
        use: jest.fn(),
      };
      jest.mocked(NestFactory.create).mockResolvedValue(app as never);
      await expect(bootstrap()).rejects.toThrow(
        'Refusing to start on 0.0.0.0 without AMADEUS_PUBLIC_HOSTS',
      );
      expect(app.close).toHaveBeenCalledTimes(1);
      expect(app.listen).not.toHaveBeenCalled();
      expect(app.use).not.toHaveBeenCalled();
    },
  );

  it('closes without listening when the public hostname configuration is invalid', async () => {
    process.env.AMADEUS_BIND_HOST = '0.0.0.0';
    process.env.AMADEUS_PUBLIC_HOSTS = 'api.example:3100';
    const app = {
      get: jest.fn().mockReturnValue({ setupRequired: () => false }),
      close: jest.fn().mockResolvedValue(undefined),
      listen: jest.fn(),
      use: jest.fn(),
    };
    jest.mocked(NestFactory.create).mockResolvedValue(app as never);
    await expect(bootstrap()).rejects.toThrow('AMADEUS_PUBLIC_HOSTS');
    expect(app.close).toHaveBeenCalledTimes(1);
    expect(app.listen).not.toHaveBeenCalled();
  });
});

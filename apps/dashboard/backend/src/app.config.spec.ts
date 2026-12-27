import { Body, Controller, INestApplication, Post } from '@nestjs/common';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import { App } from 'supertest/types';
import { JSON_BODY_LIMIT, configureApp } from './app.config';

@Controller('echo')
class EchoController {
  @Post('json')
  json(@Body() body: { text?: string }) {
    return { length: body.text?.length ?? 0 };
  }

  @Post('form')
  form(@Body() body: { name?: string }) {
    return { name: body.name ?? null };
  }
}

describe('configureApp body limits', () => {
  let app: INestApplication<App>;

  async function start(limit?: string) {
    const moduleRef = await Test.createTestingModule({ controllers: [EchoController] }).compile();
    const nest = moduleRef.createNestApplication<NestExpressApplication>({ bodyParser: false });
    configureApp(nest, limit);
    await nest.init();
    app = nest as unknown as INestApplication<App>;
  }

  afterEach(async () => {
    await app.close();
  });

  it('accepts a body above the 100 KB Express default, which is what a long chat save sends', async () => {
    await start();
    const text = 'x'.repeat(300 * 1024);

    const response = await request(app.getHttpServer()).post('/echo/json').send({ text }).expect(201);

    expect(response.body).toEqual({ length: text.length });
  });

  it('still rejects a body above the configured limit with 413', async () => {
    await start('1mb');

    await request(app.getHttpServer())
      .post('/echo/json')
      .send({ text: 'x'.repeat(2 * 1024 * 1024) })
      .expect(413);
    await request(app.getHttpServer())
      .post('/echo/json')
      .send({ text: 'x'.repeat(500 * 1024) })
      .expect(201);
  });

  it('keeps parsing urlencoded bodies after the built-in parsers are replaced', async () => {
    await start();

    const response = await request(app.getHttpServer()).post('/echo/form').type('form').send('name=Ada').expect(201);

    expect(response.body).toEqual({ name: 'Ada' });
  });

  it('sets the limit high enough for a long transcript', () => {
    expect(JSON_BODY_LIMIT).toBe('32mb');
  });

  it('reflects any origin, as main.ts did before the helper', async () => {
    await start();

    const response = await request(app.getHttpServer())
      .post('/echo/json')
      .set('Origin', 'http://localhost:1420')
      .send({ text: 'a' })
      .expect(201);

    expect(response.headers['access-control-allow-origin']).toBe('http://localhost:1420');
  });
});

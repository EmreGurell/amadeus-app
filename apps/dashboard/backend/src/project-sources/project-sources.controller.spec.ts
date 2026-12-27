import { BadRequestException, ConflictException } from '@nestjs/common';
import { EventsService } from '../events/events.service';
import { ProjectSourcesService } from './project-sources.service';
import {
  ProjectSourcesController,
  parseChatProjectId,
  parseOptionalInteger,
  parseProjectSourceId,
} from './project-sources.controller';

describe('ProjectSourcesController parameter parsers', () => {
  it('parses positive chat project and source ids', () => {
    expect(parseChatProjectId('12')).toBe(12);
    expect(parseProjectSourceId('7')).toBe(7);
  });

  it('rejects invalid project and source ids', () => {
    expect(() => parseChatProjectId('0')).toThrow(
      new BadRequestException('Geçersiz sohbet projesi id'),
    );
    expect(() => parseProjectSourceId('1.5')).toThrow(BadRequestException);
  });

  it('allows absent integers and rejects non-integer limit and offset values', () => {
    expect(parseOptionalInteger(undefined, 'limit')).toBeUndefined();
    expect(() => parseOptionalInteger('2.5', 'limit')).toThrow(
      BadRequestException,
    );
    expect(() => parseOptionalInteger('x', 'offset')).toThrow(
      BadRequestException,
    );
  });
});

describe('ProjectSourcesController summary version guards', () => {
  const setSummary = jest.fn();
  const record = jest.fn();
  const controller = new ProjectSourcesController(
    { setSummary } as unknown as ProjectSourcesService,
    { record } as unknown as EventsService,
  );

  beforeEach(() => {
    setSummary.mockReset();
    record.mockReset();
  });

  it('forwards both optional version conditions', () => {
    const body = {
      summary: 'Current',
      if_content_version: 2,
      if_updated_at: '2026-10-12T00:00:00.000Z',
    };
    expect(controller.setSummary('7', '1', body)).toEqual({ status: 'ok' });
    expect(setSummary).toHaveBeenCalledWith(7, 1, body);
    expect(record).toHaveBeenCalledTimes(1);
  });

  it.each([
    { if_content_version: 0 },
    { if_content_version: 1.5 },
    { if_content_version: '2' },
    { if_content_version: null },
    { if_updated_at: '' },
    { if_updated_at: 'invalid' },
    { if_updated_at: 123 },
    { if_updated_at: null },
  ])('rejects invalid conditions before writing: %p', (condition) => {
    expect(() =>
      controller.setSummary('7', '1', { summary: 'Current', ...condition }),
    ).toThrow(BadRequestException);
    expect(setSummary).not.toHaveBeenCalled();
    expect(record).not.toHaveBeenCalled();
  });

  it('returns the conflict without recording an update event', () => {
    setSummary.mockImplementation(() => {
      throw new ConflictException('Kaynak özet yazılırken değişti');
    });
    expect(() =>
      controller.setSummary('7', '1', { failed: true, if_content_version: 1 }),
    ).toThrow(ConflictException);
    expect(record).not.toHaveBeenCalled();
  });
});

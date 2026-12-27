import { observeToolName, unreadPayloadFromObserve } from './connector-observe';

describe('connector observe mapping', () => {
  it('reads observe_tool and ignores blanks', () => {
    expect(observeToolName({ observe_tool: 'list_unread' })).toBe('list_unread');
    expect(observeToolName({ observe_tool: '  ' })).toBeNull();
    expect(observeToolName({ transport: 'stdio' })).toBeNull();
  });

  it('prefers structured content and rejects tool errors', () => {
    expect(
      unreadPayloadFromObserve({
        is_error: false,
        structured: { messages: [{ sender: 'a@b.com', subject: 'x' }] },
        text: 'ignore',
      }),
    ).toEqual({ messages: [{ sender: 'a@b.com', subject: 'x' }] });
    expect(unreadPayloadFromObserve({ is_error: true, text: '{}' })).toBeNull();
  });

  it('parses JSON text when structured is absent', () => {
    expect(
      unreadPayloadFromObserve({
        text: '{"messages":[{"sender":"a@b.com","subject":"x"}]}',
      }),
    ).toEqual({ messages: [{ sender: 'a@b.com', subject: 'x' }] });
    expect(unreadPayloadFromObserve({ text: 'not-json' })).toBeNull();
  });
});

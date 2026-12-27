export const GMAIL_SOURCE_SKILL_ID = 'gmail-account';
export const GMAIL_READONLY_SCOPE = 'https://www.googleapis.com/auth/gmail.readonly';
export const GMAIL_MODIFY_SCOPE = 'https://www.googleapis.com/auth/gmail.modify';
export const MAX_GMAIL_UNREAD = 20;

export type GmailUnreadMessage = { sender: string; subject: string };

type GmailHeader = { name?: string; value?: string };
type GmailMetadata = {
  payload?: { headers?: GmailHeader[] };
};

export function senderFromHeader(from: string): string {
  const wrapped = from.match(/<([^>]+)>/);
  return (wrapped?.[1] ?? from).trim();
}

export function messageFromMetadata(message: GmailMetadata): GmailUnreadMessage | null {
  const headers = message.payload?.headers ?? [];
  const from = headerValue(headers, 'from');
  if (!from) return null;
  return {
    sender: senderFromHeader(from),
    subject: headerValue(headers, 'subject') ?? '',
  };
}

function headerValue(headers: GmailHeader[], name: string): string | null {
  const found = headers.find(
    (header) => header.name?.toLowerCase() === name && typeof header.value === 'string',
  );
  return found?.value?.trim() ?? null;
}

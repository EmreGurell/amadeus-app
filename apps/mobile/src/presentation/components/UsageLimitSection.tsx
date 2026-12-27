import { useMemo } from 'react';
import { checkpointTurnIdOf, turnIdOfItemId, type ActiveUsageLimit, type ServerResume } from '@amadeus/chat-core';
import type { ChatPersister } from '../../application/chat-persister.ts';
import type { ChatSession } from '../../application/chat-session.ts';
import { recoverServerResume } from '../../application/recover-server-resume.ts';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';
import { useNow } from '../hooks/use-now.ts';
import { useServerResumeCard } from '../hooks/use-server-resume-card.ts';
import { usageLimitCardView } from '../usage-limit-card-model.ts';
import { UsageLimitCard } from './UsageLimitCard.tsx';

// One limit's card (mounted per limit, so a new limit starts from nothing). On a server that owns automatic resume it
// reads that limit's intent while the app is in the foreground and brings the sent turn into the chat.
export function UsageLimitSection({ config, limit, brand, live, observedAt, owns, active, canSend, session, persister, onRetry }: {
  config: MobileConnectionConfig;
  limit: ActiveUsageLimit;
  brand?: string;
  live: boolean;
  observedAt: Date;
  owns: boolean;
  active: boolean;
  canSend: boolean;
  session: ChatSession;
  persister: ChatPersister;
  onRetry: (kind: 'continue' | 'resend') => void;
}) {
  // The limit turn's id: its item id (turn:<turn>:<seq>), else the checkpoint its opener carries. Neither: none guessed.
  const limitTurnId = useMemo(() => turnIdOfItemId(limit.item.id) ?? checkpointTurnIdOf(limit.user?.input), [limit]);
  const recover = (resume: ServerResume) => recoverServerResume({ config, sessionId: persister.sessionId, resume,
    messages: container.chatMessages, resumes: container.serverResumes, session, persister });
  const server = useServerResumeCard({ config, enabled: owns, active, limitTurnId, live, recover });
  const armed = server.state?.view.resume?.status === 'armed';
  const now = useNow(armed && active, 15_000);
  const card = usageLimitCardView({ limit, brand, live, observedAt, now, owns, ...(server.state ? { server: server.state } : {}), canSend });
  return <UsageLimitCard card={card} onToggle={server.setEnabled} onRetry={() => { if (card.retry) onRetry(card.retry.kind); }} />;
}

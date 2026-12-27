import { Inject, Injectable } from '@nestjs/common';
import { createHash } from 'node:crypto';
import { asc } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { accounts, agentSkills, agents, skills } from '../db/schema';

// Amadeus#27 6a-2. A fingerprint of the centre's configuration collections
// so an environment can ask "did anything change?" every few seconds
// without refetching everything. Each collection is hashed over its FULL
// row content, ordered by id - not just count + newest updated_at: the
// timestamp column has one-second resolution, so two edits in the same
// second (or a delete-plus-insert) would otherwise be invisible to every
// environment until some unrelated later edit happened (Sonnet review,
// 2026-09-17). The tables are small (tens of rows); hashing them on every
// poll is cheaper than a missed edit. `version` is a hash over the four
// digests; the gateway compares that one string.

export interface CollectionState {
  count: number;
  digest: string;
}

export interface SyncState {
  version: string;
  agents: CollectionState;
  skills: CollectionState;
  accounts: CollectionState;
  agent_skills: CollectionState;
}

function digestRows(rows: unknown[]): string {
  return createHash('sha256')
    .update(JSON.stringify(rows))
    .digest('hex')
    .slice(0, 16);
}

@Injectable()
export class SyncService {
  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  state(): SyncState {
    const agentRows = this.db
      .select()
      .from(agents)
      .orderBy(asc(agents.id))
      .all();
    const skillRows = this.db
      .select()
      .from(skills)
      .orderBy(asc(skills.id))
      .all();
    const accountRows = this.db
      .select()
      .from(accounts)
      .orderBy(asc(accounts.id))
      .all();
    const pairRows = this.db
      .select()
      .from(agentSkills)
      .orderBy(asc(agentSkills.agent_id), asc(agentSkills.skill_id))
      .all();

    const state = {
      agents: { count: agentRows.length, digest: digestRows(agentRows) },
      skills: { count: skillRows.length, digest: digestRows(skillRows) },
      accounts: { count: accountRows.length, digest: digestRows(accountRows) },
      agent_skills: { count: pairRows.length, digest: digestRows(pairRows) },
    };
    const version = createHash('sha256')
      .update(
        [
          state.agents.digest,
          state.skills.digest,
          state.accounts.digest,
          state.agent_skills.digest,
        ].join('|'),
      )
      .digest('hex')
      .slice(0, 16);
    return { version, ...state };
  }
}

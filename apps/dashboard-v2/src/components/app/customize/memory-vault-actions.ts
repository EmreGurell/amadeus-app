export type MemoryDecisionSender = (path: string, body: { id: string }) => Promise<unknown>;

export function decideMemoryProposal(id: string, approve: boolean, send: MemoryDecisionSender): Promise<unknown> {
  return send(approve ? "/v1/memory/approve" : "/v1/memory/reject", { id });
}

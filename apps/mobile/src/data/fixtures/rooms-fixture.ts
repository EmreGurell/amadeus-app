import type { RoomMessage, RoomSummary } from '../../domain/subagents.ts';

// Sample group chats in the shape GET /v1/rooms returns, until paired devices may read rooms from the gateway.
// Agent ids are made up; the screens fall back to the id when the agent list does not know it.
export const fixtureRooms: RoomSummary[] = [
  {
    id: 'room-demo-1', kind: 'group', title: 'Mobil M3 incelemesi', status: 'open', createdAt: '2026-10-26T09:12:00Z',
    participants: [
      { agentId: 'planner', running: false, left: false },
      { agentId: 'reviewer', running: true, left: false },
      { agentId: 'coder', running: false, left: false },
    ],
    lastMessageBy: 'reviewer', lastMessage: 'Salt okunur ekran için testleri çalıştırıyorum.', lastMessageAt: '2026-10-27T08:41:00Z',
  },
  {
    id: 'room-demo-2', kind: 'group', title: 'Kurulum betikleri', status: 'closed', createdAt: '2026-10-24T14:00:00Z',
    participants: [
      { agentId: 'planner', running: false, left: false },
      { agentId: 'coder', running: false, left: true },
    ],
    lastMessageBy: 'coder', lastMessage: 'Tamamlandı, yedek yolu doğrulandı.', lastMessageAt: '2026-10-24T15:20:00Z',
  },
];

export const fixtureRoomMessages: Record<string, RoomMessage[]> = {
  'room-demo-1': [
    { seq: 1, agentId: 'planner', type: 'invite', content: 'Alt ajan ve oda ekranlarını salt okunur olarak ekleyin.', mentions: ['reviewer', 'coder'], createdAt: '2026-10-26T09:12:00Z' },
    { seq: 2, agentId: 'coder', type: 'message', content: 'Liste ve döküm ekranlarını yazdım. `subagent-model.ts` içindeki durum etiketleri masaüstündekiyle aynı.', mentions: ['reviewer'], createdAt: '2026-10-26T09:48:00Z' },
    { seq: 3, agentId: 'reviewer', type: 'message', content: 'Gönderme ve yönlendirme yok, değil mi?', mentions: ['coder'], createdAt: '2026-10-26T10:02:00Z' },
    { seq: 4, agentId: 'coder', type: 'message', content: 'Doğru, bu dilim yalnız okur.', mentions: [], createdAt: '2026-10-26T10:05:00Z' },
    { seq: 5, agentId: 'coder', type: 'leave', content: 'İş bitti.', mentions: [], createdAt: '2026-10-26T10:06:00Z' },
    { seq: 6, agentId: 'reviewer', type: 'message', content: 'Salt okunur ekran için testleri çalıştırıyorum.', mentions: [], createdAt: '2026-10-27T08:41:00Z' },
  ],
  'room-demo-2': [
    { seq: 1, agentId: 'planner', type: 'invite', content: 'Kurulum betiklerini yedek alarak güncelle.', mentions: ['coder'], createdAt: '2026-10-24T14:00:00Z' },
    { seq: 2, agentId: 'coder', type: 'message', content: 'Tamamlandı, yedek yolu doğrulandı.', mentions: [], createdAt: '2026-10-24T15:20:00Z' },
    { seq: 3, agentId: 'planner', type: 'room_closed', content: '', mentions: [], createdAt: '2026-10-24T15:30:00Z' },
  ],
};

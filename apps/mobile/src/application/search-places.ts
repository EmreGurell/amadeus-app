import type { ChatSearchHit, MobileConnectionConfig } from '../domain/entities.ts';
import { appChatIdFor } from '../domain/places.ts';

// A computer that is asleep must not hold the server's answer back.
const MAC_WAIT_MS = 4000;

// One search over the server and, when there is one, the computer. The server's failure is the search's; the computer's is not.
export async function searchPlaces(
  server: MobileConnectionConfig, mac: MobileConnectionConfig | null,
  search: (at: MobileConnectionConfig) => Promise<ChatSearchHit[]>, macWaitMs = MAC_WAIT_MS,
): Promise<ChatSearchHit[]> {
  const at = async (config: MobileConnectionConfig) => (await search(config)).map((hit) => ({ ...hit, id: appChatIdFor(config, hit.id) }));
  if (!mac) return at(server);
  let timer: ReturnType<typeof setTimeout> | undefined;
  const onMac = Promise.race([at(mac).catch(() => []), new Promise<ChatSearchHit[]>((done) => { timer = setTimeout(() => done([]), macWaitMs); })]);
  try {
    const [first, second] = await Promise.all([at(server), onMac]);
    return [...first, ...second].sort((left, right) => right.createdAt.localeCompare(left.createdAt));
  } finally { clearTimeout(timer); }
}

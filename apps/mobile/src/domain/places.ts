// Chats live in one of two places: on the server the phone is paired with, or on the owner's computer, which the phone
// reaches through the encrypted link (src/link). Each place counts its chats from 1.
export type Place = 'server' | 'mac';

// The computer's "address" in a connection config. It exists nowhere (.invalid is reserved): requests to it go into
// the link, never to the network as they are (data/app-fetch.ts).
export const MAC_ORIGIN = 'https://mac.amadeus.invalid';

export const placeOfConfig = (config: { baseUrl: string }): Place => (config.baseUrl === MAC_ORIGIN ? 'mac' : 'server');

// The id a chat has in this app (routes, the drawer, running marks, stored choices): the server's as it is, the
// computer's moved out of its way. Requests carry the place's own id.
const MAC_BASE = 2 ** 32;
export const appChatId = (place: Place, id: number): number => (place === 'mac' ? MAC_BASE + id : id);
export const appChatIdFor = (config: { baseUrl: string }, id: number): number => appChatId(placeOfConfig(config), id);
export const placeOfChat = (appId: number): Place => (appId > MAC_BASE ? 'mac' : 'server');
export const ownChatId = (appId: number): number => (appId > MAC_BASE ? appId - MAC_BASE : appId);

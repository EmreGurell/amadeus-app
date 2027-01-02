import { Alert } from 'react-native';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { ownChatId } from '../domain/places.ts';
import { confirmDelete } from './confirm-delete.ts';
import { container } from './container.ts';

// What is done with several chats at once (ids as in this app). Each gives the ids it did not manage.

async function each(ids: readonly number[], work: (id: number) => Promise<unknown>, failed: string): Promise<number[]> {
  const kept: number[] = [];
  for (const id of ids) await work(ownChatId(id)).catch(() => { kept.push(id); });
  if (kept.length > 0) Alert.alert(`${kept.length} sohbet ${failed}`, 'Bağlantıyı kontrol edip yeniden dene.');
  return kept;
}

/** Null: the person thought better of it. */
export async function deleteChats(config: MobileConnectionConfig, ids: readonly number[]): Promise<number[] | null> {
  if (!await confirmDelete(ids.length === 1 ? 'Sohbet silinsin mi?' : `${ids.length} sohbet silinsin mi?`, 'Kalıcı olarak silinir.')) return null;
  return each(ids, (id) => container.chatLibrary.removeSession(config, id), 'silinemedi');
}

export const archiveChats = (config: MobileConnectionConfig, ids: readonly number[]): Promise<number[]> =>
  each(ids, (id) => container.chatLibrary.updateSession(config, id, { archived: true }), 'arşivlenemedi');

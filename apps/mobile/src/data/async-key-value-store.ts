import AsyncStorage from '@react-native-async-storage/async-storage';
import type { KeyValueStore } from '../domain/repositories.ts';

// Gerçek AsyncStorage yalnız burada içe aktarılır (native modül; node testleri bu dosyayı yüklemez).
export function createAsyncKeyValueStore(): KeyValueStore {
  return {
    get: (key) => AsyncStorage.getItem(key),
    set: (key, value) => AsyncStorage.setItem(key, value),
    remove: (key) => AsyncStorage.removeItem(key),
  };
}

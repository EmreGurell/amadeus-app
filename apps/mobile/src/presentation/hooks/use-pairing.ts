import { useState } from 'react';
import type { DeviceEnrollmentInput } from '../../domain/entities.ts';
import { connections, container } from '../container.ts';

export function usePairing(onPaired: () => void) {
  const [state, setState] = useState({ busy: false, error: '' });

  async function pair(input: DeviceEnrollmentInput): Promise<void> {
    setState({ busy: true, error: '' });
    try {
      await container.pairDevice(input);
      await connections.load();
      setState({ busy: false, error: '' });
      onPaired();
    } catch (error) {
      setState({ busy: false, error: error instanceof Error ? error.message : 'Eşleştirme başarısız' });
    }
  }

  return { ...state, pair };
}

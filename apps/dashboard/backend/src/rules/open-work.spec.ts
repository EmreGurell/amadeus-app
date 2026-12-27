import { presentOpenWork } from './open-work';

describe('presentOpenWork', () => {
  const milk = { id: '1', title: 'süt al' };
  const bread = { id: '2', title: 'ekmek al' };

  it('marks still-open ids as already reported and drops completed ones', () => {
    const snapshot = presentOpenWork(['1', '9'], [milk, bread]);

    expect(snapshot.items).toEqual([milk, bread]);
    expect(snapshot.previously_reported).toEqual(['1']);
    expect(snapshot.next_keys).toEqual(['1', '2']);
  });

  it('keeps an empty source as an empty snapshot', () => {
    expect(presentOpenWork(['1'], [])).toEqual({
      items: [],
      previously_reported: [],
      next_keys: [],
    });
  });
});

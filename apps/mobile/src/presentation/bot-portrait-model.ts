// Which of the ready-made portraits a bot without a picture of its own has: desktop lib/bot-portraits.ts, kept the same
// (bot-portrait-model.test.ts compares the two). The pictures are in bot-portraits.ts, which only Metro can read.
export const PORTRAIT_NAMES = ['sef', 'mimar', 'yazilimci', 'denetci', 'test', 'sistem', 'tasarimci', 'urun', 'arastirmaci', 'kutuphaneci',
  'pazarlamaci', 'metin', 'ozelkalem', 'sohbet', 'sosyal', 'yildiz', 'satis', 'ik', 'asistan'] as const;
export type PortraitName = (typeof PORTRAIT_NAMES)[number];

export const PORTRAIT_OF: Readonly<Record<string, PortraitName>> = {
  amadeus: 'sef', architect: 'mimar', coder: 'yazilimci', yazilimci: 'yazilimci', reviewer: 'denetci', qa: 'test',
  devops: 'sistem', designer: 'tasarimci', product: 'urun', researcher: 'arastirmaci', librarian: 'kutuphaneci',
  marketer: 'pazarlamaci', copywriter: 'metin', 'chief-of-staff': 'ozelkalem', companion: 'sohbet', influencer: 'sosyal',
  'satis-elemani': 'satis', 'ik-uzmani': 'ik', 'kisisel-asistan': 'asistan',
  gelistirici: 'yazilimci', kontrolcu: 'denetci', kariyer: 'ik', youtube: 'sosyal', firsatlar: 'satis',
};

// A bot made from a template and saved with a taken id ends in -2, -3 ...
export function portraitOf(agentId: string): PortraitName {
  const id = agentId.toLocaleLowerCase('en-US');
  const own = (key: string) => (Object.hasOwn(PORTRAIT_OF, key) ? PORTRAIT_OF[key] : undefined);
  return own(id) ?? own(id.replace(/-\d+$/u, '')) ?? 'yildiz';
}

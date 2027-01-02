import type { ImageSourcePropType } from 'react-native';
import type { PortraitName } from './bot-portrait-model.ts';

// Copies of the desktop's src/assets/bots.
export const PORTRAITS: Record<PortraitName, ImageSourcePropType> = {
  sef: require('../../assets/bots/sef.webp') as number,
  mimar: require('../../assets/bots/mimar.webp') as number,
  yazilimci: require('../../assets/bots/yazilimci.webp') as number,
  denetci: require('../../assets/bots/denetci.webp') as number,
  test: require('../../assets/bots/test.webp') as number,
  sistem: require('../../assets/bots/sistem.webp') as number,
  tasarimci: require('../../assets/bots/tasarimci.webp') as number,
  urun: require('../../assets/bots/urun.webp') as number,
  arastirmaci: require('../../assets/bots/arastirmaci.webp') as number,
  kutuphaneci: require('../../assets/bots/kutuphaneci.webp') as number,
  pazarlamaci: require('../../assets/bots/pazarlamaci.webp') as number,
  metin: require('../../assets/bots/metin.webp') as number,
  ozelkalem: require('../../assets/bots/ozelkalem.webp') as number,
  sohbet: require('../../assets/bots/sohbet.webp') as number,
  sosyal: require('../../assets/bots/sosyal.webp') as number,
  yildiz: require('../../assets/bots/yildiz.webp') as number,
  satis: require('../../assets/bots/satis.webp') as number,
  ik: require('../../assets/bots/ik.webp') as number,
  asistan: require('../../assets/bots/asistan.webp') as number,
};
